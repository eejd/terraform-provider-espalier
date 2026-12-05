# A development VM that does not share your home directory: home_mount must
# be set, and be "none".
resource "espalier_machine" "dev" {
  name       = "dev"
  image      = "ubuntu:24.04"
  cpus       = 4
  memory     = "8G"
  home_mount = "none"
}

output "dev_ip" {
  value = espalier_machine.dev.ip_address
}
