package provider

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"

	rresource "github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/thorstenpfister/terraform-provider-espalier/internal/client"
)

func fakeFactories(c client.Client) map[string]func() (tfprotov6.ProviderServer, error) {
	return map[string]func() (tfprotov6.ProviderServer, error){
		"espalier": providerserver.NewProtocol6WithError(&espalierProvider{version: "test", client: c}),
	}
}

// config is a resource block with the given arguments, in order; an empty
// value leaves the argument out.
func blockConfig(kind, name string, args [][2]string, extra string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "resource %q %q {\n", kind, name)
	for _, a := range args {
		if a[1] != "" {
			fmt.Fprintf(&b, "  %s = %s\n", a[0], a[1])
		}
	}
	b.WriteString(extra + "\n}\n")
	return b.String()
}

func fakeContainerConfig(cpus, memory, extra string) string {
	return blockConfig("espalier_container", "test", [][2]string{
		{"name", `"web"`}, {"image", `"busybox:1.37"`}, {"cpus", cpus}, {"memory", memory},
	}, extra)
}

func machineConfigWith(cpus, memory, homeMount, extra string) string {
	return blockConfig("espalier_machine", "test", [][2]string{
		{"name", `"dev"`}, {"image", `"alpine:3.22"`}, {"cpus", cpus}, {"memory", memory}, {"home_mount", homeMount},
	}, extra)
}

// Containers are bounded and private: no host directories, SSH agent or
// sockets, nothing published beyond loopback, no added capabilities.
func TestContainerPolicyRejects(t *testing.T) {
	f := newFakeRuntime()
	var steps []resource.TestStep
	for _, tc := range map[string]struct{ config, msg string }{
		"bind of home":      {fakeContainerConfig("2", `"512M"`, `mounts = [{ type = "bind", source = "/Users/me", target = "/home/me" }]`), "Bind mounts are not"},
		"bind of a socket":  {fakeContainerConfig("2", `"512M"`, `mounts = [{ type = "bind", source = "/var/run/docker.sock", target = "/s", read_only = true }]`), "Bind mounts are not"},
		"path as volume":    {fakeContainerConfig("2", `"512M"`, `mounts = [{ type = "volume", source = "/Users/me", target = "/h" }]`), "not the path"},
		"ssh agent":         {fakeContainerConfig("2", `"512M"`, `ssh = true`), "SSH agent forwarding"},
		"published socket":  {fakeContainerConfig("2", `"512M"`, `publish_sockets = [{ host_path = "/tmp/s.sock", container_path = "/run/s.sock" }]`), "Published sockets"},
		"capability":        {fakeContainerConfig("2", `"512M"`, `cap_add = ["CAP_NET_ADMIN"]`), "Added capabilities"},
		"wildcard port":     {fakeContainerConfig("2", `"512M"`, `ports = [{ host_ip = "0.0.0.0", host_port = 8080, container_port = 80 }]`), "loopback"},
		"wildcard v6 port":  {fakeContainerConfig("2", `"512M"`, `ports = [{ host_ip = "::", host_port = 8080, container_port = 80 }]`), "loopback"},
		"lan port":          {fakeContainerConfig("2", `"512M"`, `ports = [{ host_ip = "192.168.1.5", host_port = 8080, container_port = 80 }]`), "loopback"},
		"implicit port":     {fakeContainerConfig("2", `"512M"`, `ports = [{ host_port = 8080, container_port = 80 }]`), "host_ip"},
		"too many cpus":     {fakeContainerConfig("5", `"512M"`, ""), "between 1 and 4"},
		"no cpus":           {fakeContainerConfig("0", `"512M"`, ""), "between 1 and 4"},
		"unset cpus":        {fakeContainerConfig("", `"512M"`, ""), "cpus"},
		"too much memory":   {fakeContainerConfig("2", `"9G"`, ""), "between 1M and 8G"},
		"unbounded memory":  {fakeContainerConfig("2", `"1T"`, ""), "between 1M and 8G"},
		"unset memory":      {fakeContainerConfig("2", "", ""), "memory"},
		"reserved label":    {fakeContainerConfig("2", `"512M"`, `labels = { owner = "me" }`), "Reserved label"},
		"reserved uuid key": {fakeContainerConfig("2", `"512M"`, `labels = { "espalier.resource-uuid" = "x" }`), "Reserved label"},
	} {
		steps = append(steps, resource.TestStep{Config: tc.config, PlanOnly: true, ExpectError: regexp.MustCompile(tc.msg)})
	}
	resource.UnitTest(t, resource.TestCase{ProtoV6ProviderFactories: fakeFactories(f), Steps: steps})
	if len(f.calls) != 0 {
		t.Errorf("the runtime was called: %v", f.calls)
	}
}

// What the validation lets through unknown is checked again when the values
// are known, before anything is created.
func TestContainerPolicyCheckedAtCreate(t *testing.T) {
	f := newFakeRuntime()
	unknown := `
resource "terraform_data" "v" {
  input = { ssh = true, host = "0.0.0.0", cpus = 9, memory = "64G", source = "/Users/me" }
}

locals { v = terraform_data.v.output }
`
	for name, tc := range map[string]struct{ extra, msg string }{
		"ssh":    {`ssh = local.v.ssh`, "SSH agent forwarding"},
		"port":   {`ports = [{ host_ip = local.v.host, host_port = 8080, container_port = 80 }]`, "loopback"},
		"bind":   {`mounts = [{ type = "bind", source = local.v.source, target = "/h" }]`, "Bind mounts are not"},
		"cpus":   {`cpus = local.v.cpus`, "between 1 and 4"},
		"memory": {`memory = local.v.memory`, "between 1M and 8G"},
	} {
		t.Run(name, func(t *testing.T) {
			cpus, memory := "2", `"512M"`
			if name == "cpus" {
				cpus = "local.v.cpus"
			}
			if name == "memory" {
				memory = "local.v.memory"
			}
			extra := tc.extra
			if name == "cpus" || name == "memory" {
				extra = ""
			}
			resource.UnitTest(t, resource.TestCase{
				ProtoV6ProviderFactories: fakeFactories(f),
				Steps:                    []resource.TestStep{{Config: unknown + fakeContainerConfig(cpus, memory, extra), ExpectError: regexp.MustCompile(tc.msg)}},
			})
		})
	}
	if f.called("CreateContainer") != 0 {
		t.Errorf("a container was created: %v", f.calls)
	}
}

// Machines have the home directory unshared, explicitly, and are bounded.
func TestMachinePolicyRejects(t *testing.T) {
	f := newFakeRuntime()
	var steps []resource.TestStep
	for _, tc := range []struct{ config, msg string }{
		{machineConfigWith("2", `"2G"`, "", ""), "home_mount"},
		{machineConfigWith("2", `"2G"`, `"rw"`, ""), "must be set to"},
		{machineConfigWith("2", `"2G"`, `"ro"`, ""), "must be set to"},
		{machineConfigWith("5", `"2G"`, `"none"`, ""), "between 1 and 4"},
		{machineConfigWith("", `"2G"`, `"none"`, ""), "cpus"},
		{machineConfigWith("2", `"16G"`, `"none"`, ""), "between 1G and 8G"},
		{machineConfigWith("2", `"512M"`, `"none"`, ""), "between 1G and 8G"},
		{machineConfigWith("2", "", `"none"`, ""), "memory"},
		{machineConfigWith("2", `"2G"`, `"none"`, `virtualization = true`), "Nested virtualization"},
		{machineConfigWith("2", `"2G"`, `"none"`, `default = true`), "default"},
	} {
		steps = append(steps, resource.TestStep{Config: tc.config, PlanOnly: true, ExpectError: regexp.MustCompile(tc.msg)})
	}
	resource.UnitTest(t, resource.TestCase{ProtoV6ProviderFactories: fakeFactories(f), Steps: steps})
	if len(f.calls) != 0 {
		t.Errorf("the runtime was called: %v", f.calls)
	}
}

func TestMachinePolicyCheckedAtCreate(t *testing.T) {
	f := newFakeRuntime()
	config := `
resource "terraform_data" "v" {
  input = { home_mount = "rw" }
}
` + machineConfigWith("2", `"2G"`, "terraform_data.v.output.home_mount", "")
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: fakeFactories(f),
		Steps:                    []resource.TestStep{{Config: config, ExpectError: regexp.MustCompile("must be set to")}},
	})
	if f.called("CreateMachine") != 0 {
		t.Errorf("a machine was created: %v", f.calls)
	}
}

// The allowed shapes apply, plan empty afterwards, and destroy removes only
// what was created, leaving the ownership labels out of the configuration.
func TestAllowedResourcesApplyAndDestroy(t *testing.T) {
	f := newFakeRuntime()
	f.addContainer("neighbour", nil)
	f.addMachine("neighbour", "2026-01-01T00:00:00Z", "neighbour-aaaaaa")
	f.addImage("docker.io/library/alpine:3.22", "sha256:neighbour")
	config := `
resource "espalier_image" "test" {
  name = "busybox:1.37"
}

resource "espalier_container" "test" {
  name   = "web"
  image  = espalier_image.test.name
  cpus   = 2
  memory = "512M"
  env    = { API_KEY = "not-in-diagnostics" }
  labels = { team = "a" }
  mounts = [{ type = "tmpfs", target = "/scratch" }, { type = "volume", source = "data", target = "/data" }]
  ports  = [{ host_ip = "127.0.0.1", host_port = 18080, container_port = 80 }, { host_ip = "::1", host_port = 18081, container_port = 80 }]
}

resource "espalier_machine" "test" {
  name           = "dev"
  image          = "alpine:3.22"
  cpus           = 4
  memory         = "8G"
  home_mount     = "none"
  virtualization = false
}
`
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: fakeFactories(f),
		CheckDestroy: func(*terraform.State) error {
			if f.containers["web"] != nil || f.machines["dev"] != nil || f.images["docker.io/library/busybox:1.37"] != nil {
				return fmt.Errorf("left behind: %v", f.snapshot())
			}
			return nil
		},
		Steps: []resource.TestStep{
			{
				Config: config,
				Check: func(*terraform.State) error {
					l := f.containers["web"].Labels
					if l[ownerLabel] != "espalier-hive" || l[uuidLabel] == "" || l["team"] != "a" {
						return fmt.Errorf("labels: %v", l)
					}
					if m := f.machines["dev"]; m.HomeMount != "none" || m.Default {
						return fmt.Errorf("machine: %+v", m)
					}
					return nil
				},
			},
			{Config: config, ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()}}},
		},
	})
	for _, n := range []string{"neighbour"} {
		if f.containers[n] == nil || f.machines[n] == nil || f.images["docker.io/library/alpine:3.22"] == nil {
			t.Errorf("unrelated object %s was removed", n)
		}
	}
}

// Secrets stay out of diagnostics: the environment of a container and the
// credentials of a command that failed.
func TestSecretsStayOutOfDiagnostics(t *testing.T) {
	const secret = "hunter2-very-secret"
	run := func(_ context.Context, args ...string) ([]byte, error) {
		switch args[0] {
		case "list":
			return []byte("[]"), nil
		case "create":
			return nil, &client.ExitError{Args: args, Code: 1, Stderr: "invalid environment API_KEY=" + secret}
		}
		return nil, fmt.Errorf("unexpected %v", args)
	}
	h := containerHarness(t, client.CLI{Run: run})
	resp := h.create(context.Background(), containerPlan(obj{"env": strMap(map[string]string{"API_KEY": secret})}))
	mustHaveError(t, resp.Diagnostics, "Creating container failed")
	for _, d := range resp.Diagnostics {
		if strings.Contains(d.Summary()+d.Detail(), secret) {
			t.Errorf("secret in diagnostic %q: %s", d.Summary(), d.Detail())
		}
	}
	if !strings.Contains(errorText(resp.Diagnostics), "API_KEY="+client.Redacted) {
		t.Errorf("redacted environment missing: %s", errorText(resp.Diagnostics))
	}
}

func TestEnvIsSensitive(t *testing.T) {
	ctx := context.Background()
	var rs rresource.SchemaResponse
	NewContainerResource().Schema(ctx, rresource.SchemaRequest{}, &rs)
	if !rs.Schema.Attributes["env"].IsSensitive() {
		t.Error("the resource's env is not sensitive")
	}
	if !dataSourceAttributes(ctx, &containerDataSource{})["env"].IsSensitive() {
		t.Error("the data source's env is not sensitive")
	}
}
