# The managed data services. Each one lives in the private subnets and only
# accepts connections from the cluster's nodes.

locals {
  # Auto Mode nodes use the cluster's primary security group.
  node_sg = module.eks.cluster_primary_security_group_id
}

# Redis (Valkey): rate counters, risk scores and canary records. Cluster
# mode spreads clients across shards; each shard has a replica in another
# zone and fails over on its own.
resource "random_password" "redis" {
  length  = 48
  special = false
}

resource "aws_security_group" "redis" {
  name_prefix = "${var.name}-redis-"
  description = "Valkey for the tarpit"
  vpc_id      = module.vpc.vpc_id
  lifecycle {
    create_before_destroy = true
  }
}

resource "aws_vpc_security_group_ingress_rule" "redis" {
  security_group_id            = aws_security_group.redis.id
  referenced_security_group_id = local.node_sg
  ip_protocol                  = "tcp"
  from_port                    = 6379
  to_port                      = 6379
}

resource "aws_elasticache_subnet_group" "redis" {
  name       = "${var.name}-redis"
  subnet_ids = module.vpc.private_subnets
}

resource "aws_elasticache_replication_group" "redis" {
  replication_group_id = "${var.name}-state"
  description          = "Tarpit rate counters, risk scores and canary records"
  engine               = "valkey"
  engine_version       = "8.0"
  node_type            = var.redis_node_type
  port                 = 6379

  num_node_groups         = var.redis_shards
  replicas_per_node_group = 1
  parameter_group_name    = "default.valkey8.cluster.on"

  automatic_failover_enabled = true
  multi_az_enabled           = true
  subnet_group_name          = aws_elasticache_subnet_group.redis.name
  security_group_ids         = [aws_security_group.redis.id]

  at_rest_encryption_enabled = true
  transit_encryption_enabled = true
  auth_token                 = random_password.redis.result

  # Snapshots matter for the canary records; counters and scores rebuild
  # on their own.
  snapshot_retention_limit = var.redis_snapshot_days
  apply_immediately        = false
}

# Kafka (MSK): request events on their way to ClickHouse. TLS only, three
# brokers across three zones.
resource "aws_security_group" "kafka" {
  name_prefix = "${var.name}-kafka-"
  description = "MSK for the tarpit"
  vpc_id      = module.vpc.vpc_id
  lifecycle {
    create_before_destroy = true
  }
}

resource "aws_vpc_security_group_ingress_rule" "kafka" {
  security_group_id            = aws_security_group.kafka.id
  referenced_security_group_id = local.node_sg
  ip_protocol                  = "tcp"
  from_port                    = 9094
  to_port                      = 9094
}

resource "aws_msk_configuration" "kafka" {
  name           = "${var.name}-kafka"
  kafka_versions = [var.msk_kafka_version]
  server_properties = join("\n", [
    "auto.create.topics.enable=false",
    "default.replication.factor=3",
    "min.insync.replicas=2",
    "num.partitions=12",
    "log.retention.hours=72",
  ])
}

resource "aws_msk_cluster" "kafka" {
  cluster_name           = "${var.name}-events"
  kafka_version          = var.msk_kafka_version
  number_of_broker_nodes = 3

  broker_node_group_info {
    instance_type   = var.msk_instance_type
    client_subnets  = module.vpc.private_subnets
    security_groups = [aws_security_group.kafka.id]
    storage_info {
      ebs_storage_info {
        volume_size = var.msk_volume_gb
      }
    }
  }

  configuration_info {
    arn      = aws_msk_configuration.kafka.arn
    revision = aws_msk_configuration.kafka.latest_revision
  }

  encryption_info {
    encryption_in_transit {
      client_broker = "TLS"
      in_cluster    = true
    }
  }

  # Inside the VPC, the security group decides who may connect.
  client_authentication {
    unauthenticated = true
  }
}

# Postgres (RDS): tenants, policies, accounts and the audit log.
resource "random_password" "postgres" {
  length  = 40
  special = false
}

resource "aws_security_group" "postgres" {
  name_prefix = "${var.name}-postgres-"
  description = "Postgres for the tarpit control plane"
  vpc_id      = module.vpc.vpc_id
  lifecycle {
    create_before_destroy = true
  }
}

resource "aws_vpc_security_group_ingress_rule" "postgres" {
  security_group_id            = aws_security_group.postgres.id
  referenced_security_group_id = local.node_sg
  ip_protocol                  = "tcp"
  from_port                    = 5432
  to_port                      = 5432
}

resource "aws_db_subnet_group" "postgres" {
  name       = "${var.name}-postgres"
  subnet_ids = module.vpc.private_subnets
}

resource "aws_db_instance" "postgres" {
  identifier     = "${var.name}-control"
  engine         = "postgres"
  engine_version = "17"
  instance_class = var.postgres_instance_class

  allocated_storage     = 50
  max_allocated_storage = 500
  storage_type          = "gp3"
  storage_encrypted     = true

  db_name  = "tarpit"
  username = "tarpit"
  password = random_password.postgres.result

  multi_az               = true
  db_subnet_group_name   = aws_db_subnet_group.postgres.name
  vpc_security_group_ids = [aws_security_group.postgres.id]
  publicly_accessible    = false

  backup_retention_period         = 14
  deletion_protection             = true
  skip_final_snapshot             = false
  final_snapshot_identifier       = "${var.name}-control-final"
  performance_insights_enabled    = true
  auto_minor_version_upgrade      = true
  enabled_cloudwatch_logs_exports = ["postgresql"]
}
