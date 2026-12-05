package provider

import (
	"context"
	"fmt"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
)

// loopbackHosts are the only addresses a container's ports may be published
// on: the guest is reached from this host alone.
var loopbackHosts = []string{"127.0.0.1", "::1"}

// checkContainerPolicy rejects what this fork does not allow of a container
// (see policy.go). Values not yet known are skipped, so it runs on the
// configuration and again on the plan, once they are.
func checkContainerPolicy(ctx context.Context, c containerModel, diags *diag.Diagnostics) {
	checkLabels(c.Labels, diags)
	validateMounts(ctx, c.Mounts, diags)

	if !c.CPUs.IsUnknown() && (c.CPUs.IsNull() || c.CPUs.ValueInt64() < 1 || c.CPUs.ValueInt64() > maxCPUs) {
		diags.AddAttributeError(path.Root("cpus"), "Invalid cpus",
			fmt.Sprintf("cpus must be set, between 1 and %d: this provider only creates guests of bounded size.", maxCPUs))
	}
	if !c.Memory.IsUnknown() && c.Memory.IsNull() {
		diags.AddAttributeError(path.Root("memory"), "Invalid memory", "memory must be set: this provider only creates guests of bounded size.")
	}
	checkMemory(path.Root("memory"), c.Memory, 1<<20, diags)

	if c.SSH.ValueBool() {
		diags.AddAttributeError(path.Root("ssh"), "SSH agent forwarding is not allowed",
			"This provider never forwards the host's SSH agent into a container.")
	}
	if !c.PublishSockets.IsNull() && !c.PublishSockets.IsUnknown() && len(c.PublishSockets.Elements()) > 0 {
		diags.AddAttributeError(path.Root("publish_sockets"), "Published sockets are not allowed",
			"This provider never publishes a socket of a container on the host.")
	}
	if !c.CapAdd.IsNull() && !c.CapAdd.IsUnknown() && len(c.CapAdd.Elements()) > 0 {
		diags.AddAttributeError(path.Root("cap_add"), "Added capabilities are not allowed",
			"This provider never adds Linux capabilities to a container; drop the ones it does not need with cap_drop.")
	}

	if c.Ports.IsNull() || c.Ports.IsUnknown() {
		return
	}
	var ps []portModel
	diags.Append(c.Ports.ElementsAs(ctx, &ps, false)...)
	for _, p := range ps {
		if p.HostIP.IsUnknown() {
			continue
		}
		if !isLoopback(p.HostIP.ValueString()) {
			diags.AddAttributeError(path.Root("ports"), "Port must be published on loopback",
				fmt.Sprintf("host_ip must be 127.0.0.1 or ::1, not %q: a published port is never reachable beyond this host.", p.HostIP.ValueString()))
		}
	}
}

func isLoopback(host string) bool {
	for _, h := range loopbackHosts {
		if host == h {
			return true
		}
	}
	return false
}
