package provider

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/thorstenpfister/terraform-provider-espalier/internal/client"
)

// Provenance: the provider never adopts an object that was there before, and
// deletes only what it made. Its identity is told by the labels of a
// container, by the creation of a machine, by the digest of an image.

func containerPlan(set obj) obj {
	plan := obj{"name": str("web"), "image": str("busybox:1.37"), "cpus": num(2), "memory": str("512M"), "running": flag(true)}
	for k, v := range set {
		plan[k] = v
	}
	return plan
}

func machinePlan(set obj) obj {
	plan := obj{"name": str("dev"), "image": str("alpine:3.22"), "cpus": num(2), "memory": str("2G"), "home_mount": str("none"), "running": flag(true)}
	for k, v := range set {
		plan[k] = v
	}
	return plan
}

func containerHarness(t *testing.T, f client.Client) *harness {
	return newHarness(t, NewContainerResource, f)
}
func machineHarness(t *testing.T, f client.Client) *harness {
	return newHarness(t, NewMachineResource, f)
}
func imageHarness(t *testing.T, f client.Client) *harness { return newHarness(t, NewImageResource, f) }

func TestContainerCreateStampsOwnership(t *testing.T) {
	withUUID(t, "uuid-1")
	f := newFakeRuntime()
	resp := containerHarness(t, f).create(context.Background(), containerPlan(obj{"labels": strMap(map[string]string{"team": "a"})}))
	mustNotHaveError(t, resp.Diagnostics)
	got := f.containers["web"].Labels
	if got[ownerLabel] != "espalier-hive" || got[uuidLabel] != "uuid-1" || got["team"] != "a" || len(got) != 3 {
		t.Errorf("labels on the container: %v", got)
	}
	if u := stateAttr[string](t, resp.State, "resource_uuid"); u != "uuid-1" {
		t.Errorf("resource_uuid in state: %q", u)
	}
	// The ownership labels are not part of the configuration.
	if l := stateAttr[map[string]string](t, resp.State, "labels"); len(l) != 1 || l["team"] != "a" {
		t.Errorf("labels in state: %v", l)
	}
}

func TestContainerCreateRefusesForeign(t *testing.T) {
	for name, labels := range map[string]map[string]string{
		"unlabelled":       nil,
		"another resource": {ownerLabel: ownerValue, uuidLabel: "someone-else"},
		"same owner":       {ownerLabel: ownerValue},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakeRuntime()
			f.addContainer("web", labels)
			before := f.snapshot()
			resp := containerHarness(t, f).create(context.Background(), containerPlan(nil))
			mustHaveError(t, resp.Diagnostics, "exists already and is not managed")
			if f.called("CreateContainer") != 0 || f.called("DeleteContainer") != 0 || f.called("StartContainer") != 0 {
				t.Errorf("the runtime was changed: %v", f.calls)
			}
			if strings.Join(f.snapshot(), ";") != strings.Join(before, ";") {
				t.Errorf("foreign container changed: %v -> %v", before, f.snapshot())
			}
			if !removed(resp.State) {
				t.Error("state was recorded")
			}
		})
	}
}

// The runtime refuses the name too, if a foreign container appears between
// the check and the create: nothing of the name is ours then.
func TestContainerCreateRaceLeavesForeign(t *testing.T) {
	f := newFakeRuntime()
	f.beforeCreateContainer = func(f *fakeRuntime, name string) { f.addContainer(name, nil) }
	resp := containerHarness(t, f).create(context.Background(), containerPlan(nil))
	mustHaveError(t, resp.Diagnostics, "already exists")
	if f.called("DeleteContainer") != 0 || f.containers["web"] == nil {
		t.Errorf("foreign container was removed: %v", f.calls)
	}
	if len(resp.Diagnostics.Warnings()) == 0 {
		t.Error("no warning that the container was left in place")
	}
}

func TestContainerPartialCreateIsCleanedUp(t *testing.T) {
	withUUID(t, "uuid-1")
	f := newFakeRuntime()
	f.addContainer("other", nil)
	f.startContainerErr = errors.New("boot failed")
	resp := containerHarness(t, f).create(context.Background(), containerPlan(nil))
	mustHaveError(t, resp.Diagnostics, "boot failed")
	if f.containers["web"] != nil {
		t.Error("the container this create made was left")
	}
	if f.containers["other"] == nil || f.called("DeleteContainer other") != 0 {
		t.Error("an unrelated container was touched")
	}
	if !removed(resp.State) {
		t.Error("state was recorded")
	}
}

func TestContainerCreateCancelledMidway(t *testing.T) {
	withUUID(t, "uuid-1")
	f := newFakeRuntime()
	ctx, cancel := context.WithCancel(context.Background())
	// The CLI is killed after the runtime made the container.
	f.afterCreateContainer = func(ctx context.Context, f *fakeRuntime, name string) error {
		cancel()
		return ctx.Err()
	}
	resp := containerHarness(t, f).create(ctx, containerPlan(nil))
	mustHaveError(t, resp.Diagnostics, "context canceled")
	if f.containers["web"] != nil {
		t.Error("the cancelled create left its container")
	}
	if f.called("DeleteContainer web") != 1 {
		t.Errorf("calls: %v", f.calls)
	}
}

// What a failed create finds under the name with another identity is left.
func TestContainerCleanupSparesOthers(t *testing.T) {
	withUUID(t, "uuid-1")
	f := newFakeRuntime()
	f.afterCreateContainer = func(_ context.Context, f *fakeRuntime, name string) error {
		f.containers[name].Labels[uuidLabel] = "someone-else" // replaced under our feet
		return errors.New("create failed")
	}
	resp := containerHarness(t, f).create(context.Background(), containerPlan(nil))
	mustHaveError(t, resp.Diagnostics, "create failed")
	if f.called("DeleteContainer") != 0 || f.containers["web"] == nil {
		t.Errorf("a container that is not ours was removed: %v", f.calls)
	}
}

func TestContainerDeleteOnlyWhatItCreated(t *testing.T) {
	f := newFakeRuntime()
	f.addContainer("web", map[string]string{ownerLabel: ownerValue, uuidLabel: "uuid-other"})
	state := obj{"id": str("web"), "name": str("web"), "resource_uuid": str("uuid-1")}
	h := containerHarness(t, f)

	resp := h.delete(context.Background(), state)
	mustHaveError(t, resp.Diagnostics, "Refusing to delete")
	if f.containers["web"] == nil || f.called("DeleteContainer") != 0 {
		t.Fatalf("foreign container was deleted: %v", f.calls)
	}

	// Deleted and created again under the name by someone else: refresh drops
	// ours from state, and leaves theirs.
	rr := h.read(context.Background(), state)
	mustNotHaveError(t, rr.Diagnostics)
	if !removed(rr.State) || len(rr.Diagnostics.Warnings()) == 0 {
		t.Errorf("state kept: %v, warnings %v", rr.State.Raw, rr.Diagnostics.Warnings())
	}
	if f.containers["web"] == nil {
		t.Error("foreign container was deleted")
	}

	f.containers["web"].Labels[uuidLabel] = "uuid-1"
	mustNotHaveError(t, h.delete(context.Background(), state).Diagnostics)
	if f.containers["web"] != nil {
		t.Error("own container was not deleted")
	}
}

// Destroying again, or what is already gone, does nothing.
func TestContainerRepeatedDestroy(t *testing.T) {
	f := newFakeRuntime()
	f.addContainer("web", map[string]string{uuidLabel: "uuid-1"})
	f.addContainer("neighbour", nil)
	h := containerHarness(t, f)
	state := obj{"id": str("web"), "name": str("web"), "resource_uuid": str("uuid-1")}
	for i := range 3 {
		mustNotHaveError(t, h.delete(context.Background(), state).Diagnostics)
		if n := f.called("DeleteContainer web"); n != 1 {
			t.Fatalf("destroy %d: %d deletions: %v", i+1, n, f.calls)
		}
	}
	if f.containers["neighbour"] == nil {
		t.Error("a neighbour was deleted")
	}
}

// An import is an explicit adoption: it matches by name, and takes over the
// identity it finds.
func TestContainerImportAdopts(t *testing.T) {
	f := newFakeRuntime()
	f.addContainer("web", nil)
	h := containerHarness(t, f)
	imported := obj{"id": str("web")}
	rr := h.read(context.Background(), imported)
	mustNotHaveError(t, rr.Diagnostics)
	if removed(rr.State) {
		t.Fatal("imported container was dropped")
	}
	mustNotHaveError(t, h.delete(context.Background(), imported).Diagnostics)
	if f.containers["web"] != nil {
		t.Error("imported container was not deleted")
	}
}

func TestContainerUpdateRefusesForeign(t *testing.T) {
	f := newFakeRuntime()
	f.addContainer("web", map[string]string{uuidLabel: "uuid-other"})
	r := containerHarness(t, f).r.(*containerResource)
	var diags diag.Diagnostics
	if r.checkOwned(context.Background(), "web", types.StringValue("uuid-1"), &diags) || !diags.HasError() {
		t.Error("a foreign container passed")
	}
	if f.called("StartContainer") != 0 || f.called("StopContainer") != 0 {
		t.Errorf("a foreign container was changed: %v", f.calls)
	}
}

// Machines

func TestMachineCreateRefusesForeign(t *testing.T) {
	f := newFakeRuntime()
	f.addMachine("dev", "2026-01-01T00:00:00Z", "dev-aaaaaa")
	before := f.snapshot()
	resp := machineHarness(t, f).create(context.Background(), machinePlan(nil))
	mustHaveError(t, resp.Diagnostics, "exists already and is not managed")
	if f.called("CreateMachine") != 0 || f.called("DeleteMachine") != 0 {
		t.Errorf("the runtime was changed: %v", f.calls)
	}
	if strings.Join(f.snapshot(), ";") != strings.Join(before, ";") {
		t.Error("foreign machine changed")
	}
	if !removed(resp.State) {
		t.Error("state was recorded")
	}
}

func TestMachineCreateRecordsIdentity(t *testing.T) {
	f := newFakeRuntime()
	resp := machineHarness(t, f).create(context.Background(), machinePlan(nil))
	mustNotHaveError(t, resp.Diagnostics)
	m := f.machines["dev"]
	if got := stateAttr[string](t, resp.State, "container_id"); got != m.ContainerID || got == "" {
		t.Errorf("container_id %q, runtime %q", got, m.ContainerID)
	}
	if got := stateAttr[string](t, resp.State, "created"); got != m.Created || got == "" {
		t.Errorf("created %q, runtime %q", got, m.Created)
	}
	if got := stateAttr[string](t, resp.State, "home_mount"); got != "none" {
		t.Errorf("home_mount %q", got)
	}
}

func TestMachinePartialCreateIsCleanedUp(t *testing.T) {
	f := newFakeRuntime()
	f.addMachine("keep", "2026-01-01T00:00:00Z", "keep-aaaaaa")
	f.afterCreateMachine = func(context.Context, *fakeRuntime, string) error { return errors.New("boot timed out") }
	resp := machineHarness(t, f).create(context.Background(), machinePlan(nil))
	mustHaveError(t, resp.Diagnostics, "boot timed out")
	if f.machines["dev"] != nil {
		t.Error("the machine this create made was left")
	}
	if f.machines["keep"] == nil || f.called("DeleteMachine keep") != 0 {
		t.Error("an unrelated machine was deleted")
	}
}

func TestMachineCreateCancelledMidway(t *testing.T) {
	f := newFakeRuntime()
	ctx, cancel := context.WithCancel(context.Background())
	f.afterCreateMachine = func(ctx context.Context, _ *fakeRuntime, _ string) error {
		cancel()
		return ctx.Err()
	}
	resp := machineHarness(t, f).create(ctx, machinePlan(nil))
	mustHaveError(t, resp.Diagnostics, "context canceled")
	if f.machines["dev"] != nil || f.called("DeleteMachine dev") != 1 {
		t.Errorf("the cancelled create left its machine: %v", f.calls)
	}
}

// racingMachines reports no machine of the name the first time it is asked,
// and the runtime's, a foreign one, after: a machine that appeared between
// the existence check and the create.
type racingMachines struct {
	*fakeRuntime
	checked bool
	created string // of the machine that appears; an old time if empty
}

func (r *racingMachines) Machine(ctx context.Context, name string) (*client.Machine, error) {
	if !r.checked {
		r.checked = true
		created := r.created
		if created == "" {
			created = "2026-01-01T00:00:00Z"
		}
		r.fakeRuntime.addMachine(name, created, name+"-aaaaaa")
		return nil, nil
	}
	return r.fakeRuntime.Machine(ctx, name)
}

// A machine of the name from before the create is not the create's own, also
// if the create fails because of it.
func TestMachineCleanupSparesOlderMachine(t *testing.T) {
	f := newFakeRuntime()
	resp := machineHarness(t, &racingMachines{fakeRuntime: f}).create(context.Background(), machinePlan(nil))
	mustHaveError(t, resp.Diagnostics, "already exists")
	if f.machines["dev"] == nil || f.called("DeleteMachine") != 0 {
		t.Errorf("foreign machine was deleted: %v", f.calls)
	}
	if len(resp.Diagnostics.Warnings()) == 0 {
		t.Error("no warning that the machine was left in place")
	}
}

func TestMachineDeleteOnlyWhatItCreated(t *testing.T) {
	f := newFakeRuntime()
	h := machineHarness(t, f)
	mustNotHaveError(t, h.create(context.Background(), machinePlan(nil)).Diagnostics)
	own := *f.machines["dev"]
	state := obj{"id": str("dev"), "name": str("dev"), "container_id": str(own.ContainerID), "created": str(own.Created)}

	for name, replaced := range map[string]client.Machine{
		"other time":      {ContainerID: own.ContainerID, Created: "2026-03-03T03:03:03Z"},
		"other container": {ContainerID: "dev-bbbbbb", Created: own.Created},
	} {
		t.Run(name, func(t *testing.T) {
			replaced.Name, replaced.Status = "dev", "running"
			f.machines["dev"] = &replaced
			mustHaveError(t, h.delete(context.Background(), state).Diagnostics, "Refusing to delete")
			if f.machines["dev"] == nil || f.called("DeleteMachine") != 0 {
				t.Fatalf("foreign machine was deleted: %v", f.calls)
			}
			rr := h.read(context.Background(), state)
			if !removed(rr.State) || len(rr.Diagnostics.Warnings()) == 0 {
				t.Errorf("state kept, or no warning: %v", rr.Diagnostics)
			}
		})
	}

	f.machines["dev"] = &own
	mustNotHaveError(t, h.delete(context.Background(), state).Diagnostics)
	if f.machines["dev"] != nil {
		t.Error("own machine was not deleted")
	}
}

func TestMachineRepeatedDestroy(t *testing.T) {
	f := newFakeRuntime()
	f.addMachine("dev", "2026-01-01T00:00:00Z", "dev-aaaaaa")
	f.addMachine("neighbour", "2026-01-01T00:00:00Z", "neighbour-aaaaaa")
	h := machineHarness(t, f)
	state := obj{"id": str("dev"), "name": str("dev"), "container_id": str("dev-aaaaaa"), "created": str("2026-01-01T00:00:00Z")}
	for i := range 3 {
		mustNotHaveError(t, h.delete(context.Background(), state).Diagnostics)
		if n := f.called("DeleteMachine dev"); n != 1 {
			t.Fatalf("destroy %d: %d deletions: %v", i+1, n, f.calls)
		}
	}
	if f.machines["neighbour"] == nil {
		t.Error("a neighbour was deleted")
	}
}

func TestMachineImportAdopts(t *testing.T) {
	f := newFakeRuntime()
	f.addMachine("dev", "2026-01-01T00:00:00Z", "dev-aaaaaa")
	h := machineHarness(t, f)
	rr := h.read(context.Background(), obj{"id": str("dev")})
	mustNotHaveError(t, rr.Diagnostics)
	if removed(rr.State) {
		t.Fatal("imported machine was dropped")
	}
	if got := stateAttr[string](t, rr.State, "created"); got != "2026-01-01T00:00:00Z" {
		t.Errorf("identity not taken over: %q", got)
	}
}

// Images

func imagePlan() obj { return obj{"name": str("busybox:1.37"), "keep_locally": flag(false)} }

func TestImageCreateRefusesForeign(t *testing.T) {
	f := newFakeRuntime()
	f.addImage("docker.io/library/busybox:1.37", "sha256:foreign")
	resp := imageHarness(t, f).create(context.Background(), imagePlan())
	mustHaveError(t, resp.Diagnostics, "on this host already")
	if f.called("PullImage") != 0 || f.called("DeleteImage") != 0 {
		t.Errorf("the runtime was changed: %v", f.calls)
	}
	if !removed(resp.State) {
		t.Error("state was recorded")
	}
}

func TestImagePartialCreateIsCleanedUp(t *testing.T) {
	f := newFakeRuntime()
	f.addImage("docker.io/library/alpine:3.22", "sha256:neighbour")
	f.afterPullImage = func(context.Context, *fakeRuntime, string) error { return errors.New("connection reset") }
	resp := imageHarness(t, f).create(context.Background(), imagePlan())
	mustHaveError(t, resp.Diagnostics, "connection reset")
	if f.images["docker.io/library/busybox:1.37"] != nil {
		t.Error("the image this pull made was left")
	}
	if f.images["docker.io/library/alpine:3.22"] == nil {
		t.Error("an unrelated image was deleted")
	}
}

func TestImageCreateCancelledMidway(t *testing.T) {
	f := newFakeRuntime()
	ctx, cancel := context.WithCancel(context.Background())
	f.afterPullImage = func(ctx context.Context, _ *fakeRuntime, _ string) error {
		cancel()
		return ctx.Err()
	}
	resp := imageHarness(t, f).create(ctx, imagePlan())
	mustHaveError(t, resp.Diagnostics, "context canceled")
	if len(f.images) != 0 || f.called("DeleteImage") != 1 {
		t.Errorf("the cancelled create left its image: %v", f.calls)
	}
}

func TestImageDeleteOnlyWhatItPulled(t *testing.T) {
	f := newFakeRuntime()
	h := imageHarness(t, f)
	resp := h.create(context.Background(), imagePlan())
	mustNotHaveError(t, resp.Diagnostics)
	name := "docker.io/library/busybox:1.37"
	state := obj{"id": str(name), "name": str("busybox:1.37"), "keep_locally": flag(false), "digest": str(f.images[name].Digest)}

	own := *f.images[name]
	f.addImage(name, "sha256:replaced")
	mustHaveError(t, h.delete(context.Background(), state).Diagnostics, "Refusing to delete")
	if f.images[name] == nil || f.called("DeleteImage") != 0 {
		t.Fatalf("foreign image was deleted: %v", f.calls)
	}
	rr := h.read(context.Background(), state)
	if !removed(rr.State) || len(rr.Diagnostics.Warnings()) == 0 {
		t.Errorf("state kept, or no warning: %v", rr.Diagnostics)
	}

	f.images[name] = &own
	for i := range 3 { // repeated destroy
		mustNotHaveError(t, h.delete(context.Background(), state).Diagnostics)
		if n := f.called("DeleteImage"); n != 1 {
			t.Fatalf("destroy %d: %d deletions: %v", i+1, n, f.calls)
		}
	}
}

// A foreign machine that appears between the existence check and the create,
// in the very second the create began, looks as new as the create's own. The
// runtime refusing the name is what tells it apart: it is never deleted.
func TestMachineCreateRaceSameSecondLeavesForeign(t *testing.T) {
	f := newFakeRuntime()
	racing := &racingMachines{fakeRuntime: f, created: time.Now().UTC().Format(time.RFC3339)}
	resp := machineHarness(t, racing).create(context.Background(), machinePlan(nil))
	mustHaveError(t, resp.Diagnostics, "already exists")
	if f.machines["dev"] == nil || f.called("DeleteMachine") != 0 {
		t.Fatalf("foreign machine was deleted: %v", f.calls)
	}
	if len(resp.Diagnostics.Warnings()) == 0 || !removed(resp.State) {
		t.Errorf("no warning, or state recorded: %v", resp.Diagnostics)
	}
}

// What a Read finds in a state without identity is adopted, with a warning
// the first time only: the identity is recorded then.
func TestReadWarnsOnceWhenAdoptingIdentity(t *testing.T) {
	f := newFakeRuntime()
	f.addContainer("web", map[string]string{uuidLabel: "uuid-1"})
	f.addMachine("dev", "2026-01-01T00:00:00Z", "dev-aaaaaa")
	f.addImage("docker.io/library/busybox:1.37", "sha256:abc")
	ctx := context.Background()
	for name, tc := range map[string]struct {
		h        *harness
		imported obj
	}{
		"container": {containerHarness(t, f), obj{"id": str("web")}},
		"machine":   {machineHarness(t, f), obj{"id": str("dev")}},
		"image":     {imageHarness(t, f), obj{"id": str("docker.io/library/busybox:1.37"), "name": str("busybox:1.37")}},
	} {
		t.Run(name, func(t *testing.T) {
			first := tc.h.read(ctx, tc.imported)
			mustNotHaveError(t, first.Diagnostics)
			if removed(first.State) || len(first.Diagnostics.Warnings()) != 1 || !strings.Contains(first.Diagnostics.Warnings()[0].Summary(), "Adopting") {
				t.Fatalf("first read: removed %t, warnings %v", removed(first.State), first.Diagnostics.Warnings())
			}
			// The state as written by the first read.
			recorded := obj{"id": str(tc.h.stringIn(first.State, "id")), "name": str(tc.h.stringIn(first.State, "name"))}
			for _, k := range map[string][]string{"container": {"resource_uuid"}, "machine": {"created", "container_id"}, "image": {"digest"}}[name] {
				recorded[k] = str(tc.h.stringIn(first.State, k))
			}
			second := tc.h.read(ctx, recorded)
			mustNotHaveError(t, second.Diagnostics)
			if removed(second.State) || len(second.Diagnostics.Warnings()) != 0 {
				t.Errorf("second read: removed %t, warnings %v", removed(second.State), second.Diagnostics.Warnings())
			}
		})
	}
}

// A memory too large for int64 is refused, not wrapped into a small one.
func TestMemoryOverflowRefused(t *testing.T) {
	const huge = "17179869188G" // 2^64 + 4G bytes: wraps to 4G
	var diags diag.Diagnostics
	checkMachinePolicy(machineModel{
		CPUs: types.Int64Value(2), Memory: types.StringValue(huge), HomeMount: types.StringValue("none"),
	}, &diags)
	mustHaveError(t, diags, "between 1G and 8G")
	diags = nil
	checkContainerPolicy(context.Background(), containerModel{
		CPUs: types.Int64Value(2), Memory: types.StringValue(huge),
		Mounts: types.ListNull(mountType), Ports: types.ListNull(portType), PublishSockets: types.ListNull(socketType),
		CapAdd: types.SetNull(types.StringType), Labels: types.MapNull(types.StringType),
	}, &diags)
	mustHaveError(t, diags, "between 1M and 8G")
	if _, err := client.ParseMemorySize(huge); err == nil {
		t.Error("the client accepted it")
	}
}
