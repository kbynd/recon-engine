// Package tbserver downloads the matching TigerBeetle binary (once, cached),
// formats a fresh single-replica datafile, starts the process, and waits
// until the client can connect.
package tbserver

import (
	"archive/zip"
	"bytes"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"time"

	tigerbeetle_go "github.com/tigerbeetle/tigerbeetle-go"
	"github.com/tigerbeetle/tigerbeetle-go/pkg/types"
)

// version must match the tigerbeetle-go client version in go.mod.
const version = "0.16.78"

// Start formats a fresh TigerBeetle datafile in dir, starts the process,
// and returns a ready client plus a cleanup func. Calls log.Fatal on error.
func Start(dir string) (tigerbeetle_go.Client, func()) {
	c, _, stop := StartAddr(dir)
	return c, stop
}

// StartAddr is like Start but also returns the TB listen address so callers
// can log it or write it for external clients (e.g. cmd/worker) to connect.
func StartAddr(dir string) (tigerbeetle_go.Client, string, func()) {
	bin := ensureBinary()
	port := freePort()
	dataFile := filepath.Join(dir, "0_0.tigerbeetle")

	if _, err := os.Stat(dataFile); os.IsNotExist(err) {
		out, err := exec.Command(bin,
			"format", "--cluster=0", "--replica=0", "--replica-count=1", dataFile,
		).CombinedOutput()
		if err != nil {
			log.Fatalf("tbserver: format failed: %v\n%s", err, out)
		}
		log.Printf("tbserver: formatted new datafile at %s", dataFile)
	} else {
		log.Printf("tbserver: reusing existing datafile at %s", dataFile)
	}

	addr := fmt.Sprintf("127.0.0.1:%d", port)
	cmd := exec.Command(bin, "start", "--addresses="+addr, "--cache-grid=256MiB", dataFile)
	var tbErr bytes.Buffer
	cmd.Stderr = &tbErr
	if err := cmd.Start(); err != nil {
		log.Fatalf("tbserver: start failed: %v", err)
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()

	client := waitReady(addr, 15*time.Second, exited, &tbErr)
	return client, addr, func() {
		client.Close()
		_ = cmd.Process.Kill()
		<-exited
	}
}

func waitReady(addr string, timeout time.Duration, exited <-chan error, stderr *bytes.Buffer) tigerbeetle_go.Client {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		select {
		case err := <-exited:
			log.Fatalf("tbserver: tigerbeetle exited early (%v):\n%s", err, stderr.String())
		default:
		}
		c, err := tigerbeetle_go.NewClient(types.ToUint128(0), []string{addr})
		if err != nil {
			time.Sleep(50 * time.Millisecond)
			continue
		}
		if err := c.Nop(); err != nil {
			c.Close()
			time.Sleep(50 * time.Millisecond)
			continue
		}
		return c
	}
	log.Fatalf("tbserver: not ready at %s after %v\n%s", addr, timeout, stderr.String())
	panic("unreachable")
}

func freePort() int {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		log.Fatalf("tbserver: freePort: %v", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port
}

func ensureBinary() string {
	cacheDir, err := os.UserCacheDir()
	if err != nil {
		log.Fatalf("tbserver: UserCacheDir: %v", err)
	}
	bin := filepath.Join(cacheDir, "tbtest", version, "tigerbeetle")
	if _, err := os.Stat(bin); err == nil {
		return bin
	}
	if err := os.MkdirAll(filepath.Dir(bin), 0o755); err != nil {
		log.Fatalf("tbserver: mkdir cache: %v", err)
	}
	downloadBinary(bin)
	return bin
}

func downloadBinary(dst string) {
	var platform string
	switch runtime.GOOS {
	case "darwin":
		platform = "universal-macos"
	case "linux":
		arch := map[string]string{"amd64": "x86_64", "arm64": "aarch64"}[runtime.GOARCH]
		if arch == "" {
			log.Fatalf("tbserver: unsupported GOARCH: %s", runtime.GOARCH)
		}
		platform = arch + "-linux"
	default:
		log.Fatalf("tbserver: unsupported GOOS: %s", runtime.GOOS)
	}

	url := fmt.Sprintf(
		"https://github.com/tigerbeetle/tigerbeetle/releases/download/%s/tigerbeetle-%s.zip",
		version, platform,
	)
	log.Printf("tbserver: downloading TigerBeetle %s …", version)

	resp, err := http.Get(url) //nolint:gosec
	if err != nil {
		log.Fatalf("tbserver: download %s: %v", url, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		log.Fatalf("tbserver: download %s: HTTP %d", url, resp.StatusCode)
	}

	data, err := io.ReadAll(resp.Body)
	if err != nil {
		log.Fatalf("tbserver: read body: %v", err)
	}

	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		log.Fatalf("tbserver: unzip: %v", err)
	}
	for _, f := range zr.File {
		if filepath.Base(f.Name) != "tigerbeetle" {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			log.Fatalf("tbserver: open zip entry: %v", err)
		}
		defer rc.Close()
		out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
		if err != nil {
			log.Fatalf("tbserver: create binary: %v", err)
		}
		if _, err := io.Copy(out, rc); err != nil {
			_ = out.Close()
			log.Fatalf("tbserver: write binary: %v", err)
		}
		_ = out.Close()
		log.Printf("tbserver: TigerBeetle %s ready at %s", version, dst)
		return
	}
	log.Fatalf("tbserver: tigerbeetle not found in zip %s", url)
}
