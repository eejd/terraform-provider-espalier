package provider

import (
	"context"
	"crypto/sha256"
	"fmt"
	"maps"
	"sort"
	"sync"
	"time"

	"github.com/thorstenpfister/terraform-provider-espalier/internal/client"
)

// fakeRuntime is an in-memory container runtime for the kinds the fork is
// qualified for: images, containers and machines. It records every mutating
// call, and its methods fail once their context is done, as the CLI does
// when it is killed. Hooks inject failures after the runtime has already
// made an object, which is how a partial create or a cancelled one looks.
type fakeRuntime struct {
	client.Client

	mu         sync.Mutex
	containers map[string]*client.Container
	machines   map[string]*client.Machine
	images     map[string]*client.Image
	calls      []string
	nextID     int

	// afterCreate* run once the object exists, and return the create's error.
	afterCreateContainer func(ctx context.Context, f *fakeRuntime, name string) error
	afterCreateMachine   func(ctx context.Context, f *fakeRuntime, name string) error
	afterPullImage       func(ctx context.Context, f *fakeRuntime, ref string) error
	startContainerErr    error
	// beforeCreate* run before it does, and may make a foreign object appear.
	beforeCreateContainer func(f *fakeRuntime, name string)
}

func newFakeRuntime() *fakeRuntime {
	return &fakeRuntime{
		containers: map[string]*client.Container{},
		machines:   map[string]*client.Machine{},
		images:     map[string]*client.Image{},
	}
}

// called returns how often a mutating call was made, e.g. "DeleteContainer".
func (f *fakeRuntime) called(prefix string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if len(c) >= len(prefix) && c[:len(prefix)] == prefix {
			n++
		}
	}
	return n
}

func (f *fakeRuntime) record(call string) { f.calls = append(f.calls, call) }

func (f *fakeRuntime) Version(context.Context) (string, error) { return testedCLIVersion, nil }

func (f *fakeRuntime) ImageName(_ context.Context, reference string) (string, error) {
	return client.NormalizeReference(reference, "docker.io"), nil
}

// Containers

func (f *fakeRuntime) Container(ctx context.Context, name string) (*client.Container, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	c, ok := f.containers[name]
	if !ok {
		return nil, nil
	}
	copied := *c
	copied.Labels = maps.Clone(c.Labels)
	return &copied, nil
}

func (f *fakeRuntime) CreateContainer(ctx context.Context, spec client.ContainerSpec) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if f.beforeCreateContainer != nil {
		f.beforeCreateContainer(f, spec.Name)
	}
	f.mu.Lock()
	f.record("CreateContainer " + spec.Name)
	if _, ok := f.containers[spec.Name]; ok {
		f.mu.Unlock()
		return &client.ExitError{Args: []string{"create", "--name", spec.Name}, Code: 1, Stderr: "container " + spec.Name + " already exists"}
	}
	spec.Image = client.NormalizeReference(spec.Image, "docker.io")
	// What the runtime fills in.
	spec.Platform, spec.User, spec.Workdir, spec.Runtime = "linux/arm64/v8", "0:0", "/", "container-runtime-linux"
	bytes, _ := parseSize(spec.Memory)
	f.containers[spec.Name] = &client.Container{ContainerSpec: spec, MemoryBytes: bytes, State: "stopped"}
	f.mu.Unlock()
	if f.afterCreateContainer != nil {
		return f.afterCreateContainer(ctx, f, spec.Name)
	}
	return nil
}

func (f *fakeRuntime) StartContainer(ctx context.Context, name string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("StartContainer " + name)
	if f.startContainerErr != nil {
		return f.startContainerErr
	}
	f.containers[name].State = "running"
	return nil
}

func (f *fakeRuntime) StopContainer(ctx context.Context, name string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("StopContainer " + name)
	f.containers[name].State = "stopped"
	return nil
}

func (f *fakeRuntime) DeleteContainer(ctx context.Context, name string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("DeleteContainer " + name)
	delete(f.containers, name)
	return nil
}

// addContainer puts a container there before the provider acts, as another
// tool or operator would.
func (f *fakeRuntime) addContainer(name string, labels map[string]string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.containers[name] = &client.Container{
		ContainerSpec: client.ContainerSpec{Name: name, Image: "docker.io/library/busybox:1.37", CPUs: 1, Labels: labels},
		MemoryBytes:   1 << 30, State: "running",
	}
}

// Machines

func (f *fakeRuntime) Machine(ctx context.Context, name string) (*client.Machine, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	m, ok := f.machines[name]
	if !ok {
		return nil, nil
	}
	copied := *m
	return &copied, nil
}

func (f *fakeRuntime) CreateMachine(ctx context.Context, spec client.MachineSpec) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f.mu.Lock()
	f.record("CreateMachine " + spec.Name)
	if _, ok := f.machines[spec.Name]; ok {
		f.mu.Unlock()
		return &client.ExitError{Args: []string{"machine", "create", "--name", spec.Name}, Code: 1, Stderr: "machine " + spec.Name + " already exists"}
	}
	f.nextID++
	bytes, _ := parseSize(spec.Settings.Memory)
	status := "stopped"
	if spec.Boot {
		status = "running"
	}
	homeMount := spec.Settings.HomeMount
	if homeMount == "" {
		homeMount = "rw" // the runtime's default
	}
	f.machines[spec.Name] = &client.Machine{
		Name: spec.Name, ContainerID: fmt.Sprintf("%s-%06x", spec.Name, f.nextID),
		Created: time.Now().UTC().Format(time.RFC3339),
		Image:   client.NormalizeReference(spec.Image, "docker.io"), Digest: "sha256:bfe7", Platform: "linux/arm64",
		User: "me", UID: 501, GID: 20, Home: "/home/me",
		CPUs: spec.Settings.CPUs, MemoryBytes: bytes, HomeMount: homeMount,
		Default: len(f.machines) == 0, Status: status, DiskSize: 1 << 20,
	}
	f.mu.Unlock()
	if f.afterCreateMachine != nil {
		return f.afterCreateMachine(ctx, f, spec.Name)
	}
	return nil
}

func (f *fakeRuntime) SetMachine(ctx context.Context, name string, _ client.MachineSettings) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("SetMachine " + name)
	return ctx.Err()
}

func (f *fakeRuntime) StartMachine(ctx context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("StartMachine " + name)
	f.machines[name].Status = "running"
	return ctx.Err()
}

func (f *fakeRuntime) StopMachine(ctx context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("StopMachine " + name)
	f.machines[name].Status = "stopped"
	return ctx.Err()
}

func (f *fakeRuntime) DeleteMachine(ctx context.Context, name string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("DeleteMachine " + name)
	delete(f.machines, name)
	return nil
}

// addMachine puts a machine there before the provider acts.
func (f *fakeRuntime) addMachine(name, created, containerID string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.machines[name] = &client.Machine{
		Name: name, ContainerID: containerID, Created: created, Image: "docker.io/library/alpine:3.22", Digest: "sha256:bfe7",
		Platform: "linux/arm64", User: "me", UID: 501, GID: 20, Home: "/home/me", CPUs: 2, MemoryBytes: 1 << 30,
		HomeMount: "rw", Status: "running",
	}
}

// Images

func (f *fakeRuntime) Image(ctx context.Context, reference string) (*client.Image, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	name := client.NormalizeReference(reference, "docker.io")
	f.mu.Lock()
	defer f.mu.Unlock()
	img, ok := f.images[name]
	if !ok {
		return nil, nil
	}
	copied := *img
	return &copied, nil
}

func digestOf(name string) string { return fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(name))) }

func (f *fakeRuntime) PullImage(ctx context.Context, spec client.ImageSpec) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	name := client.NormalizeReference(spec.Reference, "docker.io")
	f.mu.Lock()
	f.record("PullImage " + name)
	f.images[name] = &client.Image{Name: name, Digest: digestOf(name), Platforms: []string{"linux/arm64"}}
	f.mu.Unlock()
	if f.afterPullImage != nil {
		return f.afterPullImage(ctx, f, name)
	}
	return nil
}

func (f *fakeRuntime) DeleteImage(ctx context.Context, name string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("DeleteImage " + name)
	delete(f.images, name)
	return nil
}

// addImage puts an image there before the provider acts.
func (f *fakeRuntime) addImage(name, digest string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.images[name] = &client.Image{Name: name, Digest: digest, Platforms: []string{"linux/arm64"}}
}

// snapshot is every object by kind and name, for comparing before and after.
func (f *fakeRuntime) snapshot() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for n, c := range f.containers {
		out = append(out, fmt.Sprintf("container %s %v", n, c.Labels))
	}
	for n, m := range f.machines {
		out = append(out, fmt.Sprintf("machine %s %s %s", n, m.ContainerID, m.Created))
	}
	for n, i := range f.images {
		out = append(out, fmt.Sprintf("image %s %s", n, i.Digest))
	}
	sort.Strings(out)
	return out
}
