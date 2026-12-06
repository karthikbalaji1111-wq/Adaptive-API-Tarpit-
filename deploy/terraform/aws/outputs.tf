output "proxy_hostname" {
  description = "Public address of the proxy fleet. Point your API's DNS at it."
  value       = try(data.kubernetes_service_v1.proxy.status[0].load_balancer[0].ingress[0].hostname, "")
}

output "dashboard_hostname" {
  description = "Internal address of the dashboard, when a certificate was given."
  value       = try(kubernetes_service_v1.dashboard[0].status[0].load_balancer[0].ingress[0].hostname, "")
}

output "kubeconfig_command" {
  description = "Run this to use kubectl with the new cluster."
  value       = "aws eks update-kubeconfig --region ${var.region} --name ${module.eks.cluster_name}"
}

output "admin_token" {
  description = "Machine token with full access to the control plane API."
  value       = random_password.admin_token.result
  sensitive   = true
}

output "bootstrap_admin_password" {
  description = "First password for the dashboard admin. Change it after signing in."
  value       = random_password.bootstrap_admin.result
  sensitive   = true
}
