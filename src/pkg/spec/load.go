package spec

import (
	"embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/cuecontext"
	"cuelang.org/go/cue/errors"
	"cuelang.org/go/cue/load"
	"lukechampine.com/blake3"
)

//go:embed schema.cue
var schemaFS embed.FS

// LoadResult holds the decoded, statically verified LedgerSpec along with
// canonical JSON and its content hash (for Option B versioning and diffs).
type LoadResult struct {
	Spec          *LedgerSpec
	CanonicalJSON []byte
	ContentHash   string // hex-encoded BLAKE3 of CanonicalJSON
}

// LoadDir loads all .cue files in dir, unifies them against #LedgerSpec,
// validates concrete values, decodes into LedgerSpec, and runs static verification.
func LoadDir(dir string) (*LoadResult, error) {
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return nil, fmt.Errorf("spec: resolve dir %q: %w", dir, err)
	}
	info, err := os.Stat(absDir)
	if err != nil {
		return nil, fmt.Errorf("spec: stat %q: %w", absDir, err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("spec: %q is not a directory", absDir)
	}

	ctx := cuecontext.New()
	insts := load.Instances([]string{"."}, &load.Config{Dir: absDir})
	if len(insts) == 0 {
		return nil, fmt.Errorf("spec: no CUE instances found in %q", absDir)
	}
	if insts[0].Err != nil {
		return nil, fmt.Errorf("spec: load CUE %q: %s", absDir, formatCUEErr(insts[0].Err))
	}

	val := ctx.BuildInstance(insts[0])
	if err := val.Err(); err != nil {
		return nil, fmt.Errorf("spec: build CUE %q: %s", absDir, formatCUEErr(err))
	}

	return unifyAndDecode(ctx, val)
}

// LoadString parses a standalone CUE source string, unifies it against
// #LedgerSpec, decodes it, and runs static verification. Useful for unit tests
// and Option B runtime config uploads.
func LoadString(src string) (*LoadResult, error) {
	ctx := cuecontext.New()
	val := ctx.CompileString(src)
	if err := val.Err(); err != nil {
		return nil, fmt.Errorf("spec: compile CUE: %s", formatCUEErr(err))
	}
	return unifyAndDecode(ctx, val)
}

func unifyAndDecode(ctx *cue.Context, val cue.Value) (*LoadResult, error) {
	schemaBytes, err := schemaFS.ReadFile("schema.cue")
	if err != nil {
		return nil, fmt.Errorf("spec: read embedded schema.cue: %w", err)
	}
	schemaVal := ctx.CompileBytes(schemaBytes)
	if err := schemaVal.Err(); err != nil {
		return nil, fmt.Errorf("spec: compile embedded schema.cue: %s", formatCUEErr(err))
	}
	ledgerSchema := schemaVal.LookupPath(cue.ParsePath("#LedgerSpec"))
	if err := ledgerSchema.Err(); err != nil {
		return nil, fmt.Errorf("spec: lookup #LedgerSpec: %s", formatCUEErr(err))
	}

	unified := ledgerSchema.Unify(val)
	if err := unified.Validate(cue.Concrete(true)); err != nil {
		return nil, fmt.Errorf("spec: schema validation failed:\n%s", formatCUEErr(err))
	}

	rawJSON, err := unified.MarshalJSON()
	if err != nil {
		return nil, fmt.Errorf("spec: marshal canonical JSON: %w", err)
	}

	var decoded LedgerSpec
	if err := json.Unmarshal(rawJSON, &decoded); err != nil {
		return nil, fmt.Errorf("spec: decode LedgerSpec: %w", err)
	}

	if err := Verify(&decoded); err != nil {
		return nil, err
	}

	// Re-marshal decoded struct for stable deterministic hashing.
	canonical, err := json.Marshal(&decoded)
	if err != nil {
		return nil, fmt.Errorf("spec: canonical marshal: %w", err)
	}
	sum := blake3.Sum256(canonical)

	return &LoadResult{
		Spec:          &decoded,
		CanonicalJSON: canonical,
		ContentHash:   hex.EncodeToString(sum[:]),
	}, nil
}

// ReadDirSource reads all top-level .cue files in dir and combines them into
// a single standalone CUE source string (preserving comments and keeping a single
// package header) suitable for storage in config_versions and editing in the
// Option B Runtime Configurator UI.
func ReadDirSource(dir string) (string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", fmt.Errorf("spec: read dir %q: %w", dir, err)
	}
	var files []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".cue") {
			files = append(files, e.Name())
		}
	}
	sort.Strings(files)
	if len(files) == 0 {
		return "", fmt.Errorf("spec: no .cue files found in %q", dir)
	}

	var out strings.Builder
	pkgEmitted := false
	for i, name := range files {
		raw, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return "", fmt.Errorf("spec: read %s: %w", name, err)
		}
		if i > 0 {
			out.WriteString("\n")
		}
		fmt.Fprintf(&out, "// === %s ===\n", name)
		for _, line := range strings.Split(string(raw), "\n") {
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(trimmed, "package ") {
				if pkgEmitted {
					continue
				}
				pkgEmitted = true
			}
			out.WriteString(line)
			out.WriteByte('\n')
		}
	}
	return out.String(), nil
}

func formatCUEErr(err error) string {
	errs := errors.Errors(err)
	if len(errs) == 0 {
		return err.Error()
	}
	lines := make([]string, 0, len(errs))
	for _, e := range errs {
		lines = append(lines, "  - "+strings.TrimSpace(errors.Details(e, nil)))
	}
	sort.Strings(lines)
	return strings.Join(lines, "\n")
}
