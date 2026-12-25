# ECS Fargate HA Service for recon-engine + ALB + Secrets Manager

resource "random_password" "admin_key" {
  length  = 40
  special = false
}

resource "aws_secretsmanager_secret" "admin_key" {
  name_prefix = "${local.name_prefix}-admin-key-"
  description = "Admin Bearer token (RECON_ADMIN_KEY) for recon-engine"
}

resource "aws_secretsmanager_secret_version" "admin_key" {
  secret_id     = aws_secretsmanager_secret.admin_key.id
  secret_string = random_password.admin_key.result
}

resource "aws_cloudwatch_log_group" "engine" {
  name              = "/ecs/${local.name_prefix}/recon-engine"
  retention_in_days = 30
}

resource "aws_ecs_cluster" "main" {
  name = "${local.name_prefix}-cluster"
  setting {
    name  = "containerInsights"
    value = "enabled"
  }
}

resource "aws_iam_role" "ecs_exec" {
  name = "${local.name_prefix}-ecs-exec-role"
  assume_role_policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Effect    = "Allow"
      Principal = { Service = "ecs-tasks.amazonaws.com" }
      Action    = "sts:AssumeRole"
    }]
  })
}

resource "aws_iam_role_policy_attachment" "ecs_exec_managed" {
  role       = aws_iam_role.ecs_exec.name
  policy_arn = "arn:aws:iam::aws:policy/service-role/AmazonECSTaskExecutionRolePolicy"
}

resource "aws_iam_role_policy" "ecs_read_secrets" {
  name = "${local.name_prefix}-read-secrets"
  role = aws_iam_role.ecs_exec.id
  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Effect   = "Allow"
      Action   = ["secretsmanager:GetSecretValue"]
      Resource = [aws_secretsmanager_secret.database_url.arn, aws_secretsmanager_secret.admin_key.arn]
    }]
  })
}

resource "aws_lb" "engine" {
  name               = "${local.name_prefix}-alb"
  load_balancer_type = "application"
  internal           = false
  security_groups    = [aws_security_group.alb.id]
  subnets            = aws_subnet.public[*].id
}

resource "aws_lb_target_group" "engine" {
  name        = "${local.name_prefix}-tg"
  port        = 8080
  protocol    = "HTTP"
  target_type = "ip"
  vpc_id      = aws_vpc.main.id

  health_check {
    path                = "/healthz"
    interval            = 10
    timeout             = 5
    healthy_threshold   = 2
    unhealthy_threshold = 3
    matcher             = "200"
  }
}

resource "aws_lb_listener" "http" {
  load_balancer_arn = aws_lb.engine.arn
  port              = 80
  protocol          = "HTTP"

  dynamic "default_action" {
    for_each = var.acm_certificate_arn != "" ? [1] : []
    content {
      type = "redirect"
      redirect {
        port        = "443"
        protocol    = "HTTPS"
        status_code = "HTTP_301"
      }
    }
  }

  dynamic "default_action" {
    for_each = var.acm_certificate_arn == "" ? [1] : []
    content {
      type             = "forward"
      target_group_arn = aws_lb_target_group.engine.arn
    }
  }
}

resource "aws_lb_listener" "https" {
  count             = var.acm_certificate_arn != "" ? 1 : 0
  load_balancer_arn = aws_lb.engine.arn
  port              = 443
  protocol          = "HTTPS"
  ssl_policy        = "ELBSecurityPolicy-TLS13-1-2-2021-06"
  certificate_arn   = var.acm_certificate_arn

  default_action {
    type             = "forward"
    target_group_arn = aws_lb_target_group.engine.arn
  }
}

resource "aws_ecs_task_definition" "engine" {
  family                   = "${local.name_prefix}-recon-engine"
  network_mode             = "awsvpc"
  requires_compatibilities = ["FARGATE"]
  cpu                      = tostring(var.engine_cpu)
  memory                   = tostring(var.engine_memory)
  execution_role_arn       = aws_iam_role.ecs_exec.arn

  container_definitions = jsonencode([
    {
      name      = "recon-engine"
      image     = var.engine_image
      essential = true
      command = [
        "--listen=0.0.0.0:8080",
        "--tb-addr=${local.tb_addresses_csv}",
        "--tb-batch=true",
        "--tb-batch-max=4096",
        "--tb-batch-window=1ms",
        "--db-max-conns=32",
        "--sched-poll=5s",
        "--sweep-poll=15s",
        "--sync-poll=5s",
        "--log-format=json"
      ]
      secrets = [
        { name = "DATABASE_URL", valueFrom = aws_secretsmanager_secret.database_url.arn },
        { name = "RECON_ADMIN_KEY", valueFrom = aws_secretsmanager_secret.admin_key.arn }
      ]
      portMappings = [{ containerPort = 8080, protocol = "tcp" }]
      logConfiguration = {
        logDriver = "awslogs"
        options = {
          awslogs-group         = aws_cloudwatch_log_group.engine.name
          awslogs-region        = var.aws_region
          awslogs-stream-prefix = "engine"
        }
      }
    }
  ])
}

resource "aws_ecs_service" "engine" {
  name            = "${local.name_prefix}-recon-engine"
  cluster         = aws_ecs_cluster.main.id
  task_definition = aws_ecs_task_definition.engine.arn
  desired_count   = var.engine_desired_count
  launch_type     = "FARGATE"

  deployment_minimum_healthy_percent = 66
  deployment_maximum_percent         = 200

  network_configuration {
    subnets          = aws_subnet.app[*].id
    security_groups  = [aws_security_group.engine.id]
    assign_public_ip = false
  }

  load_balancer {
    target_group_arn = aws_lb_target_group.engine.arn
    container_name   = "recon-engine"
    container_port   = 8080
  }

  depends_on = [aws_instance.tb, aws_db_instance.postgres]
}
