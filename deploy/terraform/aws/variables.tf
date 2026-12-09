variable "name" {
  description = "Name for the cluster and every resource around it."
  type        = string
  default     = "tarpit"
}

variable "region" {
  description = "AWS region to deploy into."
  type        = string
  default     = "us-east-1"
}

variable "tags" {
  description = "Extra tags for every resource."
  type        = map(string)
  default     = {}
}

variable "vpc_cidr" {
  description = "Address range for the VPC."
  type        = string
  default     = "10.40.0.0/16"
}

variable "single_nat_gateway" {
  description = "One NAT gateway instead of one per zone. Cheaper, but an outage in that zone cuts outbound traffic for all of them."
  type        = bool
  default     = false
}

variable "kubernetes_version" {
  description = "EKS Kubernetes version."
  type        = string
  default     = "1.34"
}

variable "api_allowed_cidrs" {
  description = "Networks allowed to reach the Kubernetes API from outside the VPC, such as your office or CI runners. Terraform itself needs to reach it to install the chart."
  type        = list(string)

  validation {
    condition     = length(var.api_allowed_cidrs) > 0
    error_message = "List at least one network, or run Terraform from inside the VPC and adapt eks.tf to keep the API private."
  }
}

variable "redis_node_type" {
  description = "ElastiCache node type."
  type        = string
  default     = "cache.r7g.large"
}

variable "redis_shards" {
  description = "ElastiCache shards. Rate counters are spread across them by client."
  type        = number
  default     = 2
}

variable "redis_snapshot_days" {
  description = "Days of daily Valkey snapshots to keep. Canary records live there for 180 days and are the evidence for canary lookups."
  type        = number
  default     = 7
  validation {
    condition     = var.redis_snapshot_days >= 1 && var.redis_snapshot_days <= 35
    error_message = "ElastiCache keeps between 1 and 35 daily snapshots."
  }
}

variable "msk_instance_type" {
  description = "MSK broker instance type."
  type        = string
  default     = "kafka.m7g.large"
}

variable "msk_kafka_version" {
  description = "Kafka version for MSK."
  type        = string
  default     = "3.9.x"
}

variable "msk_volume_gb" {
  description = "Disk per MSK broker."
  type        = number
  default     = 200
}

variable "postgres_instance_class" {
  description = "RDS instance class for the control plane database."
  type        = string
  default     = "db.t4g.medium"
}

variable "clickhouse_dsn" {
  description = "ClickHouse to use, such as a ClickHouse Cloud service. Leave empty to run a single ClickHouse server inside the cluster."
  type        = string
  default     = ""
  sensitive   = true
}

variable "clickhouse_cluster" {
  description = "Cluster name, from remote_servers, when clickhouse_dsn points at a self-managed ClickHouse cluster that lists every replica. Tables are then replicated. Leave empty for ClickHouse Cloud or a single server."
  type        = string
  default     = ""

  validation {
    condition     = can(regex("^[A-Za-z0-9_.-]*$", var.clickhouse_cluster))
    error_message = "clickhouse_cluster may only hold letters, digits, dots, dashes and underscores."
  }
}

variable "clickhouse_volume_gb" {
  description = "Disk for the in-cluster ClickHouse server."
  type        = number
  default     = 200
}

variable "image_tag" {
  description = "Tag of the tarpit images to run."
  type        = string
  default     = "0.4.0"
}

variable "bootstrap_admin_email" {
  description = "Email of the first dashboard admin. Its password is generated and shown as an output."
  type        = string
}

variable "control_certificate_arn" {
  description = "ACM certificate for the dashboard. When set, the control plane gets an internal load balancer that serves HTTPS. When empty, reach it with kubectl port-forward."
  type        = string
  default     = ""
}

variable "proxy_certificate_arn" {
  description = "ACM certificate for the public API. When set, the proxy's load balancer serves HTTPS on port 443 with it. TLS then ends at the load balancer, so the proxy cannot take JA4 fingerprints; use proxy_tls_secret to keep them."
  type        = string
  default     = ""
}

variable "proxy_tls_secret" {
  description = "Name of a kubernetes.io/tls Secret in the release's namespace, such as one cert-manager issues. When set, the proxy ends TLS itself on port 443 behind a load balancer that passes TCP through, and sees each client's JA4 fingerprint."
  type        = string
  default     = ""

  validation {
    condition     = var.proxy_tls_secret == "" || var.proxy_certificate_arn == ""
    error_message = "Set proxy_certificate_arn or proxy_tls_secret, not both: TLS ends either at the load balancer or at the proxy."
  }
}
