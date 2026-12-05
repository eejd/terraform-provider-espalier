package provider

import (
	"context"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	rschema "github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"

	"github.com/thorstenpfister/terraform-provider-espalier/internal/client"
)

// These tests call a resource's create, read and delete the way Terraform
// does, against a fake runtime, without a Terraform binary: what is under
// test is what the provider does to the runtime, in particular when an
// operation fails or is cancelled halfway.

// obj sets attributes of a plan or state; the others are null, or, in a plan,
// unknown if computed.
type obj map[string]tftypes.Value

func str(s string) tftypes.Value { return tftypes.NewValue(tftypes.String, s) }
func num(n int64) tftypes.Value  { return tftypes.NewValue(tftypes.Number, n) }
func flag(b bool) tftypes.Value  { return tftypes.NewValue(tftypes.Bool, b) }
func strMap(m map[string]string) tftypes.Value {
	values := map[string]tftypes.Value{}
	for k, v := range m {
		values[k] = str(v)
	}
	return tftypes.NewValue(tftypes.Map{ElementType: tftypes.String}, values)
}

type harness struct {
	t      *testing.T
	r      resource.Resource
	schema rschema.Schema
	typ    tftypes.Object
}

func newHarness(t *testing.T, newResource func() resource.Resource, c client.Client) *harness {
	t.Helper()
	ctx := context.Background()
	r := newResource()
	var cr resource.ConfigureResponse
	r.(resource.ResourceWithConfigure).Configure(ctx, resource.ConfigureRequest{ProviderData: &providerData{client: c}}, &cr)
	if cr.Diagnostics.HasError() {
		t.Fatal(cr.Diagnostics)
	}
	var sr resource.SchemaResponse
	r.Schema(ctx, resource.SchemaRequest{}, &sr)
	return &harness{t: t, r: r, schema: sr.Schema, typ: sr.Schema.Type().TerraformType(ctx).(tftypes.Object)}
}

func (h *harness) value(set obj, unknownComputed bool) tftypes.Value {
	attrs := map[string]tftypes.Value{}
	for name, typ := range h.typ.AttributeTypes {
		switch v, ok := set[name]; {
		case ok:
			attrs[name] = v
		case unknownComputed && h.schema.Attributes[name].IsComputed():
			attrs[name] = tftypes.NewValue(typ, tftypes.UnknownValue)
		default:
			attrs[name] = tftypes.NewValue(typ, nil)
		}
	}
	return tftypes.NewValue(h.typ, attrs)
}

func (h *harness) state(set obj) tfsdk.State {
	return tfsdk.State{Schema: h.schema, Raw: h.value(set, false)}
}

func (h *harness) create(ctx context.Context, plan obj) resource.CreateResponse {
	resp := resource.CreateResponse{State: tfsdk.State{Schema: h.schema, Raw: tftypes.NewValue(h.typ, nil)}}
	h.r.Create(ctx, resource.CreateRequest{Plan: tfsdk.Plan{Schema: h.schema, Raw: h.value(plan, true)}}, &resp)
	return resp
}

func (h *harness) read(ctx context.Context, state obj) resource.ReadResponse {
	st := h.state(state)
	resp := resource.ReadResponse{State: st}
	h.r.Read(ctx, resource.ReadRequest{State: st}, &resp)
	return resp
}

func (h *harness) delete(ctx context.Context, state obj) resource.DeleteResponse {
	st := h.state(state)
	resp := resource.DeleteResponse{State: st}
	h.r.Delete(ctx, resource.DeleteRequest{State: st}, &resp)
	return resp
}

// removed reports whether the state was dropped: a resource that is gone.
func removed(st tfsdk.State) bool { return st.Raw.IsNull() }

func stateAttr[T any](t *testing.T, st tfsdk.State, name string) T {
	t.Helper()
	var v T
	if d := st.GetAttribute(context.Background(), path.Root(name), &v); d.HasError() {
		t.Fatal(d)
	}
	return v
}

// errorText is all the text of the error diagnostics, for what must not be in it.
func errorText(d diag.Diagnostics) string {
	var b strings.Builder
	for _, e := range d {
		b.WriteString(e.Summary() + " " + e.Detail() + "\n")
	}
	return b.String()
}

func mustHaveError(t *testing.T, d diag.Diagnostics, contains string) {
	t.Helper()
	if !d.HasError() {
		t.Fatalf("no error, want one containing %q", contains)
	}
	if !strings.Contains(errorText(d), contains) {
		t.Fatalf("error does not contain %q: %s", contains, errorText(d))
	}
}

func mustNotHaveError(t *testing.T, d diag.Diagnostics) {
	t.Helper()
	if d.HasError() {
		t.Fatal(errorText(d))
	}
}

func withUUID(t *testing.T, uuid string) {
	t.Helper()
	prior := newUUID
	newUUID = func() string { return uuid }
	t.Cleanup(func() { newUUID = prior })
}

// stringIn is a string attribute of a state, "" if null.
func (h *harness) stringIn(st tfsdk.State, name string) string {
	h.t.Helper()
	var v types.String
	if d := st.GetAttribute(context.Background(), path.Root(name), &v); d.HasError() {
		h.t.Fatal(d)
	}
	return v.ValueString()
}
