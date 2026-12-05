package provider

import (
	"context"
	"crypto/rand"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// This fork of the provider is qualified for one use: an operator-attended,
// local, transient Linux guest. Its policy is fixed, not configurable:
//   - guests are bounded in CPUs and memory;
//   - nothing from the host's home directory, SSH agent or sockets reaches a
//     guest, and nothing a guest listens on is reachable beyond loopback;
//   - the provider only deletes what it created, or what was explicitly
//     imported, and never adopts an object that was there before.

const (
	maxCPUs        = 4
	maxMemoryBytes = 8 << 30

	// Ownership labels the provider stamps on the containers it creates,
	// where ownerValue says who and uuidLabel which resource: a container
	// that has been deleted and created again under the same name differs.
	ownerLabel = "owner"
	ownerValue = "espalier-hive"
	uuidLabel  = "espalier.resource-uuid"
)

// cleanupTimeout bounds what a failed or cancelled create may spend on
// removing what it made; it runs with a context that is not cancelled.
var cleanupTimeout = time.Minute

// newUUID returns a random (version 4) UUID.
var newUUID = func() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err) // the system's random source failed
	}
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}

// cleanupContext is for removing what a create made: it outlives the
// cancellation of the operation, which is often why the create failed.
func cleanupContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
}

func reservedLabel(key string) bool { return key == ownerLabel || key == uuidLabel }

// stampLabels returns labels with the ownership labels of the resource uuid.
func stampLabels(labels map[string]string, uuid string) map[string]string {
	stamped := make(map[string]string, len(labels)+2)
	for k, v := range labels {
		stamped[k] = v
	}
	stamped[ownerLabel], stamped[uuidLabel] = ownerValue, uuid
	return stamped
}

// userLabels returns the labels without the ownership labels, which are not
// part of the configuration.
func userLabels(labels map[string]string) map[string]string {
	user := make(map[string]string, len(labels))
	for k, v := range labels {
		if !reservedLabel(k) {
			user[k] = v
		}
	}
	return user
}

// checkLabels rejects labels that would pass for ownership labels.
func checkLabels(labels types.Map, diags *diag.Diagnostics) {
	if labels.IsNull() || labels.IsUnknown() {
		return
	}
	var reserved []string
	for k := range labels.Elements() {
		if reservedLabel(k) {
			reserved = append(reserved, k)
		}
	}
	sort.Strings(reserved)
	if len(reserved) > 0 {
		diags.AddAttributeError(path.Root("labels"), "Reserved label",
			fmt.Sprintf("The labels %s are set by the provider to tell the containers it created from others, and cannot be configured.", strings.Join(reserved, ", ")))
	}
}

// checkMemory rejects a memory size above the fork's ceiling, or of nothing.
// A size that is unknown or not a size is left to other validation.
func checkMemory(at path.Path, memory types.String, min int64, diags *diag.Diagnostics) {
	if memory.IsNull() || memory.IsUnknown() {
		return
	}
	b, ok := parseSize(memory.ValueString())
	if !ok {
		if sizePattern.MatchString(memory.ValueString()) { // too large for int64
			diags.AddAttributeError(at, "Invalid memory", fmt.Sprintf(
				"memory must be between %s and %s, not %s: this provider only creates guests of bounded size.",
				formatSize(min), formatSize(maxMemoryBytes), memory.ValueString()))
		}
		return
	}
	if b < min || b > maxMemoryBytes {
		diags.AddAttributeError(at, "Invalid memory", fmt.Sprintf(
			"memory must be between %s and %s, not %s: this provider only creates guests of bounded size.",
			formatSize(min), formatSize(maxMemoryBytes), memory.ValueString()))
	}
}
