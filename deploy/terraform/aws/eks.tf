# EKS in Auto Mode: AWS runs the nodes, storage driver and load balancer
# controller, so the cluster needs no node groups or add-ons of its own.
module "eks" {
  source  = "terraform-aws-modules/eks/aws"
  version = "~> 21.0"

  name               = var.name
  kubernetes_version = var.kubernetes_version

  endpoint_public_access       = true
  endpoint_public_access_cidrs = var.api_allowed_cidrs

  # Whoever runs Terraform can administer the cluster.
  enable_cluster_creator_admin_permissions = true

  compute_config = {
    enabled    = true
    node_pools = ["general-purpose", "system"]
  }

  vpc_id                   = module.vpc.vpc_id
  subnet_ids               = module.vpc.private_subnets
  control_plane_subnet_ids = module.vpc.intra_subnets

  enabled_log_types = ["api", "audit", "authenticator"]
}

# Encrypted gp3 volumes from the Auto Mode storage driver, kept when a
# claim is deleted so a mistake cannot wipe ClickHouse.
resource "kubernetes_storage_class_v1" "gp3" {
  metadata {
    name = "gp3-retain"
  }
  storage_provisioner    = "ebs.csi.eks.amazonaws.com"
  reclaim_policy         = "Retain"
  volume_binding_mode    = "WaitForFirstConsumer"
  allow_volume_expansion = true
  parameters = {
    type      = "gp3"
    encrypted = "true"
  }
}

resource "kubernetes_namespace_v1" "tarpit" {
  metadata {
    name = var.name
    labels = {
      "pod-security.kubernetes.io/enforce" = "restricted"
    }
  }
}
