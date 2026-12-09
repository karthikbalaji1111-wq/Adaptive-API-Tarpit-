# Machine tokens and the deception seed. They live in Terraform state, so
# keep the state encrypted and access to it narrow.
resource "random_password" "admin_token" {
  length  = 48
  special = false
}

resource "random_password" "read_token" {
  length  = 48
  special = false
}

resource "random_password" "deception_secret" {
  length  = 64
  special = false
}

resource "random_password" "bootstrap_admin" {
  length  = 24
  special = false
}

resource "kubernetes_secret_v1" "tarpit" {
  metadata {
    name      = "tarpit"
    namespace = kubernetes_namespace_v1.tarpit.metadata[0].name
  }
  data = {
    "database-url"             = "postgres://tarpit:${random_password.postgres.result}@${aws_db_instance.postgres.endpoint}/tarpit?sslmode=require"
    "clickhouse-dsn"           = local.clickhouse_dsn
    "admin-token"              = random_password.admin_token.result
    "read-token"               = random_password.read_token.result
    "deception-secret"         = random_password.deception_secret.result
    "redis-password"           = random_password.redis.result
    "bootstrap-admin-password" = random_password.bootstrap_admin.result
  }
}

locals {
  # The public API is served over HTTPS when TLS ends at either the load
  # balancer or the proxy.
  proxy_https = var.proxy_certificate_arn != "" || var.proxy_tls_secret != ""
}

resource "helm_release" "tarpit" {
  name      = var.name
  namespace = kubernetes_namespace_v1.tarpit.metadata[0].name
  chart     = "${path.module}/../../helm/tarpit"
  wait      = true
  timeout   = 900

  values = [yamlencode({
    fullnameOverride = var.name
    image            = { tag = var.image_tag }
    secrets          = { create = false, existingSecret = kubernetes_secret_v1.tarpit.metadata[0].name }

    redis = {
      addrs   = ["${aws_elasticache_replication_group.redis.configuration_endpoint_address}:6379"]
      cluster = true
      tls     = true
    }
    kafka = {
      brokers    = split(",", aws_msk_cluster.kafka.bootstrap_brokers_tls)
      tls        = true
      partitions = 12
      replicas   = 3
    }

    proxy = {
      service = {
        type              = "LoadBalancer"
        loadBalancerClass = "eks.amazonaws.com/nlb"
        port              = local.proxy_https ? 443 : 80
        # IP targets with client IP preservation, so the proxy sees each
        # client's real address without trusting any header.
        annotations = merge({
          "service.beta.kubernetes.io/aws-load-balancer-scheme"                  = "internet-facing"
          "service.beta.kubernetes.io/aws-load-balancer-target-type"             = "ip"
          "service.beta.kubernetes.io/aws-load-balancer-target-group-attributes" = "preserve_client_ip.enabled=true,deregistration_delay.timeout_seconds=30"
          }, var.proxy_certificate_arn == "" ? {} : {
          "service.beta.kubernetes.io/aws-load-balancer-ssl-cert"               = var.proxy_certificate_arn
          "service.beta.kubernetes.io/aws-load-balancer-ssl-ports"              = "http"
          "service.beta.kubernetes.io/aws-load-balancer-ssl-negotiation-policy" = "ELBSecurityPolicy-TLS13-1-2-2021-06"
        })
      }
      tls = { secretName = var.proxy_tls_secret }
    }

    control = {
      bootstrapAdminEmail = var.bootstrap_admin_email
    }

    scorer = {
      clickhouseCluster = var.clickhouse_cluster
    }

    # The dashboard load balancer reaches the control plane from inside
    # the VPC.
    networkPolicy = {
      controlFrom = [{ ipBlock = { cidr = var.vpc_cidr } }]
    }
  })]

  depends_on = [
    kubernetes_stateful_set_v1.clickhouse,
    kubernetes_service_v1.clickhouse,
  ]
}

# The dashboard, on an internal load balancer that serves HTTPS with the
# given certificate. Only created when a certificate is set.
resource "kubernetes_service_v1" "dashboard" {
  count = var.control_certificate_arn == "" ? 0 : 1
  metadata {
    name      = "${var.name}-dashboard"
    namespace = kubernetes_namespace_v1.tarpit.metadata[0].name
    annotations = {
      "service.beta.kubernetes.io/aws-load-balancer-scheme"      = "internal"
      "service.beta.kubernetes.io/aws-load-balancer-target-type" = "ip"
      "service.beta.kubernetes.io/aws-load-balancer-ssl-cert"    = var.control_certificate_arn
      "service.beta.kubernetes.io/aws-load-balancer-ssl-ports"   = "https"
    }
  }
  spec {
    type                = "LoadBalancer"
    load_balancer_class = "eks.amazonaws.com/nlb"
    selector = {
      "app.kubernetes.io/instance"  = var.name
      "app.kubernetes.io/component" = "control"
    }
    port {
      name        = "https"
      port        = 443
      target_port = "http"
    }
  }
  depends_on = [helm_release.tarpit]
}

data "kubernetes_service_v1" "proxy" {
  metadata {
    name      = "${var.name}-proxy"
    namespace = kubernetes_namespace_v1.tarpit.metadata[0].name
  }
  depends_on = [helm_release.tarpit]
}
