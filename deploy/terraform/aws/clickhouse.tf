# One ClickHouse server inside the cluster, used when no clickhouse_dsn is
# given. It is enough for a few thousand requests a second. For more, or
# for replication, point clickhouse_dsn at ClickHouse Cloud or a cluster
# run by the ClickHouse operator instead.

locals {
  own_clickhouse = var.clickhouse_dsn == ""
  clickhouse_dsn = local.own_clickhouse ? "clickhouse://tarpit:${random_password.clickhouse.result}@clickhouse.${var.name}.svc:9000/tarpit" : var.clickhouse_dsn
}

resource "random_password" "clickhouse" {
  length  = 40
  special = false
}

resource "kubernetes_secret_v1" "clickhouse" {
  count = local.own_clickhouse ? 1 : 0
  metadata {
    name      = "clickhouse"
    namespace = kubernetes_namespace_v1.tarpit.metadata[0].name
  }
  data = {
    CLICKHOUSE_USER                      = "tarpit"
    CLICKHOUSE_PASSWORD                  = random_password.clickhouse.result
    CLICKHOUSE_DB                        = "tarpit"
    CLICKHOUSE_DEFAULT_ACCESS_MANAGEMENT = "1"
  }
}

resource "kubernetes_stateful_set_v1" "clickhouse" {
  count = local.own_clickhouse ? 1 : 0
  metadata {
    name      = "clickhouse"
    namespace = kubernetes_namespace_v1.tarpit.metadata[0].name
    labels    = { "app.kubernetes.io/name" = "clickhouse" }
  }
  spec {
    service_name = "clickhouse"
    replicas     = 1
    selector {
      match_labels = { "app.kubernetes.io/name" = "clickhouse" }
    }
    template {
      metadata {
        labels = { "app.kubernetes.io/name" = "clickhouse" }
      }
      spec {
        automount_service_account_token = false
        security_context {
          run_as_non_root = true
          run_as_user     = 101
          run_as_group    = 101
          fs_group        = 101
          seccomp_profile {
            type = "RuntimeDefault"
          }
        }
        container {
          name  = "clickhouse"
          image = "clickhouse/clickhouse-server:25.8"
          env_from {
            secret_ref {
              name = kubernetes_secret_v1.clickhouse[0].metadata[0].name
            }
          }
          port {
            name           = "native"
            container_port = 9000
          }
          port {
            name           = "http"
            container_port = 8123
          }
          security_context {
            allow_privilege_escalation = false
            capabilities {
              drop = ["ALL"]
            }
          }
          resources {
            requests = { cpu = "1", memory = "4Gi" }
            limits   = { memory = "8Gi" }
          }
          readiness_probe {
            http_get {
              path = "/ping"
              port = "http"
            }
            period_seconds = 5
          }
          volume_mount {
            name       = "data"
            mount_path = "/var/lib/clickhouse"
          }
        }
      }
    }
    volume_claim_template {
      metadata {
        name = "data"
      }
      spec {
        access_modes       = ["ReadWriteOnce"]
        storage_class_name = kubernetes_storage_class_v1.gp3.metadata[0].name
        resources {
          requests = { storage = "${var.clickhouse_volume_gb}Gi" }
        }
      }
    }
  }
}

resource "kubernetes_service_v1" "clickhouse" {
  count = local.own_clickhouse ? 1 : 0
  metadata {
    name      = "clickhouse"
    namespace = kubernetes_namespace_v1.tarpit.metadata[0].name
  }
  spec {
    selector = { "app.kubernetes.io/name" = "clickhouse" }
    port {
      name        = "native"
      port        = 9000
      target_port = "native"
    }
    port {
      name        = "http"
      port        = 8123
      target_port = "http"
    }
  }
}

# ClickHouse takes no traffic except from the tarpit's own pods.
resource "kubernetes_network_policy_v1" "clickhouse" {
  count = local.own_clickhouse ? 1 : 0
  metadata {
    name      = "clickhouse"
    namespace = kubernetes_namespace_v1.tarpit.metadata[0].name
  }
  spec {
    pod_selector {
      match_labels = { "app.kubernetes.io/name" = "clickhouse" }
    }
    policy_types = ["Ingress"]
    ingress {
      from {
        pod_selector {
          match_labels = { "app.kubernetes.io/part-of" = "tarpit" }
        }
      }
    }
  }
}
