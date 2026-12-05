package provider

import (
	"context"
	"fmt"
	"maps"
	"math"
	"regexp"
	"slices"
	"strconv"

	"github.com/hashicorp/terraform-plugin-framework-validators/listvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/listplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/thorstenpfister/terraform-provider-espalier/internal/client"
)

type containerResource struct {
	client client.Client
}

type containerModel struct {
	ID             types.String `tfsdk:"id"`
	Name           types.String `tfsdk:"name"`
	Image          types.String `tfsdk:"image"`
	Entrypoint     types.List   `tfsdk:"entrypoint"`
	Command        types.List   `tfsdk:"command"`
	Env            types.Map    `tfsdk:"env"`
	Workdir        types.String `tfsdk:"workdir"`
	CPUs           types.Int64  `tfsdk:"cpus"`
	Memory         types.String `tfsdk:"memory"`
	Labels         types.Map    `tfsdk:"labels"`
	Networks       types.List   `tfsdk:"networks"`
	Mounts         types.List   `tfsdk:"mounts"`
	Ports          types.List   `tfsdk:"ports"`
	CapAdd         types.Set    `tfsdk:"cap_add"`
	CapDrop        types.Set    `tfsdk:"cap_drop"`
	Platform       types.String `tfsdk:"platform"`
	User           types.String `tfsdk:"user"`
	ReadOnly       types.Bool   `tfsdk:"read_only"`
	Init           types.Bool   `tfsdk:"init"`
	Rosetta        types.Bool   `tfsdk:"rosetta"`
	SSH            types.Bool   `tfsdk:"ssh"`
	NoDNS          types.Bool   `tfsdk:"no_dns"`
	DNS            types.Object `tfsdk:"dns"`
	ShmSize        types.String `tfsdk:"shm_size"`
	Ulimits        types.List   `tfsdk:"ulimits"`
	PublishSockets types.List   `tfsdk:"publish_sockets"`
	Scheme         types.String `tfsdk:"scheme"`
	Kernel         types.String `tfsdk:"kernel"`
	KernelArgs     types.List   `tfsdk:"kernel_args"`
	InitImage      types.String `tfsdk:"init_image"`
	Runtime        types.String `tfsdk:"runtime"`
	Virtualization types.Bool   `tfsdk:"virtualization"`
	TTY            types.Bool   `tfsdk:"tty"`
	ReadOnlyPaths  types.List   `tfsdk:"read_only_paths"`
	MaskedPaths    types.List   `tfsdk:"masked_paths"`
	Running        types.Bool   `tfsdk:"running"`
	State          types.String `tfsdk:"state"`
	Addresses      types.List   `tfsdk:"addresses"`
	ResourceUUID   types.String `tfsdk:"resource_uuid"`
}

type addressModel struct {
	Network     types.String `tfsdk:"network"`
	IPv4        types.String `tfsdk:"ipv4_address"`
	IPv4Gateway types.String `tfsdk:"ipv4_gateway"`
	IPv6        types.String `tfsdk:"ipv6_address"`
	MAC         types.String `tfsdk:"mac_address"`
}

var addressType = types.ObjectType{AttrTypes: map[string]attr.Type{
	"network":      types.StringType,
	"ipv4_address": types.StringType,
	"ipv4_gateway": types.StringType,
	"ipv6_address": types.StringType,
	"mac_address":  types.StringType,
}}

var sizePattern = regexp.MustCompile(`^([0-9]+)([KMGTP]?)$`)

var (
	_ resource.ResourceWithConfigure      = &containerResource{}
	_ resource.ResourceWithImportState    = &containerResource{}
	_ resource.ResourceWithModifyPlan     = &containerResource{}
	_ resource.ResourceWithValidateConfig = &containerResource{}
)

// NewContainerResource returns the espalier_container resource.
func NewContainerResource() resource.Resource { return &containerResource{} }

func (r *containerResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_container"
}

func (r *containerResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	// The runtime cannot change a container: arguments replace it, except
	// running. Defaults the image or runtime fill in are computed.
	replace := []planmodifier.String{stringplanmodifier.RequiresReplace()}
	resp.Schema = schema.Schema{
		MarkdownDescription: "A container of the container runtime (`container create`), each a lightweight VM. " +
			"Changing any argument except `running` replaces the container. Its addresses may change whenever it restarts.\n\n" +
			"This fork only creates bounded, private containers: `cpus` (at most 4) and `memory` (at most 8G) are " +
			"required; `ports` are published on loopback only; and bind mounts, `ssh`, `publish_sockets` and `cap_add` " +
			"are rejected. It never adopts a container that exists already: creating one under a name in use fails, " +
			"and a container is only deleted if it still carries the `resource_uuid` label the provider stamped on it " +
			"(an imported one, if it has none, by its name). Importing is the explicit way to adopt a container.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				MarkdownDescription: "The container's name.",
				Computed:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"name": schema.StringAttribute{
				MarkdownDescription: "Name of the container, also its hostname.",
				Required:            true,
				PlanModifiers:       replace,
			},
			"image": schema.StringAttribute{
				MarkdownDescription: "Image reference, resolved like `espalier_image`'s `name`. The runtime pulls it " +
					"if it is missing; use `espalier_image` to control pulling and pin versions.",
				Required: true, // replaced in ModifyPlan
			},
			"entrypoint": schema.ListAttribute{
				MarkdownDescription: "Executable and leading arguments that replace the image's entrypoint; the " +
					"image's command is then dropped too, as with Docker. Defaults to the image's entrypoint (null " +
					"if it has none).",
				ElementType: types.StringType,
				Optional:    true,
				Computed:    true,
				Validators:  []validator.List{listvalidator.SizeAtLeast(1)},
				PlanModifiers: []planmodifier.List{
					listplanmodifier.RequiresReplaceIfConfigured(), listplanmodifier.UseStateForUnknown(),
				},
			},
			"command": schema.ListAttribute{
				MarkdownDescription: "Arguments to the entrypoint, like Docker's `CMD` and Kubernetes' `args`; for an " +
					"image without an entrypoint, the whole process. Defaults to the image's command.",
				ElementType: types.StringType,
				Optional:    true,
				Computed:    true,
				Validators:  []validator.List{listvalidator.SizeAtLeast(1)},
				PlanModifiers: []planmodifier.List{
					listplanmodifier.RequiresReplaceIfConfigured(), listplanmodifier.UseStateForUnknown(),
				},
			},
			"env": schema.MapAttribute{
				MarkdownDescription: "Environment variables, on top of the image's environment. Their values are " +
					"sensitive and never shown in errors or logs.",
				ElementType:   types.StringType,
				Optional:      true,
				Sensitive:     true,
				PlanModifiers: replaceMap,
			},
			"workdir": schema.StringAttribute{
				MarkdownDescription: "Working directory of the process. Defaults to the image's, else `/`.",
				Optional:            true,
				Computed:            true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplaceIfConfigured(), stringplanmodifier.UseStateForUnknown(),
				},
			},
			"cpus": schema.Int64Attribute{
				MarkdownDescription: "Number of CPUs, from 1 to 4. Required: this fork only creates bounded containers.",
				Required:            true,
				PlanModifiers:       []planmodifier.Int64{int64planmodifier.RequiresReplace()},
			},
			"memory": schema.StringAttribute{
				MarkdownDescription: "Memory in bytes, with an optional `K`, `M`, `G`, `T` or `P` suffix, e.g. `512M`, " +
					"at most `8G`. Required: this fork only creates bounded containers.",
				Required: true, // replaced in ModifyPlan
				Validators: []validator.String{
					stringvalidator.RegexMatches(sizePattern, "must be a number of bytes with an optional K, M, G, T or P suffix"),
				},
			},
			"labels": schema.MapAttribute{
				MarkdownDescription: "Labels attached to the container. `owner` and `espalier.resource-uuid` are set by " +
					"the provider to tell the containers it created from others, and cannot be configured.",
				ElementType:   types.StringType,
				Optional:      true,
				PlanModifiers: replaceMap,
			},
			"running": schema.BoolAttribute{
				MarkdownDescription: "Whether the container should run. Changes start or stop it in place; a container " +
					"stopped outside Terraform is started again. Defaults to `true`.",
				Optional: true,
				Computed: true,
				Default:  booldefault.StaticBool(true),
			},
			"state": schema.StringAttribute{
				MarkdownDescription: "State as the runtime reports it, e.g. `running` or `stopped`.",
				Computed:            true,
			},
			"resource_uuid": schema.StringAttribute{
				MarkdownDescription: "Identifies this resource's container: the provider stamps it, with `owner=espalier-hive`, " +
					"as the label `espalier.resource-uuid` when it creates the container, and only deletes or changes a " +
					"container that still has it. Null for an imported container that has no such label.",
				Computed:      true,
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"addresses": schema.ListNestedAttribute{
				MarkdownDescription: "Addresses of the running container, one per network. Empty while it is stopped; " +
					"they may change when it restarts.",
				Computed: true,
				NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
					"network":      schema.StringAttribute{MarkdownDescription: "Network name.", Computed: true},
					"ipv4_address": schema.StringAttribute{MarkdownDescription: "IPv4 address with prefix length.", Computed: true},
					"ipv4_gateway": schema.StringAttribute{MarkdownDescription: "IPv4 gateway.", Computed: true},
					"ipv6_address": schema.StringAttribute{MarkdownDescription: "IPv6 address with prefix length.", Computed: true},
					"mac_address":  schema.StringAttribute{MarkdownDescription: "MAC address.", Computed: true},
				}},
			},
		},
	}
	maps.Copy(resp.Schema.Attributes, attachmentAttributes())
	maps.Copy(resp.Schema.Attributes, optionAttributes())
	resp.Schema.Attributes = withSchemaRules(resp.Schema.Attributes)
}

func (r *containerResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var cfg containerModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() {
		return
	}
	checkContainerPolicy(ctx, cfg, &resp.Diagnostics)
	validateOptions(ctx, cfg, &resp.Diagnostics)
}

func (r *containerResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.client = clientFrom(req.ProviderData, &resp.Diagnostics)
}

func (r *containerResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan containerModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	// Values unknown when the configuration was validated are known now.
	checkContainerPolicy(ctx, plan, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	name := plan.Name.ValueString()
	existing, err := r.client.Container(ctx, name)
	if err != nil {
		resp.Diagnostics.AddError("Reading container failed", err.Error())
		return
	}
	if existing != nil {
		resp.Diagnostics.AddError("Container already exists", fmt.Sprintf(
			"A container named %s exists already and is not managed by Terraform. This provider never adopts one: "+
				"choose another name, or import it explicitly with `terraform import`.", name))
		return
	}
	spec := client.ContainerSpec{
		Name:    name,
		Image:   plan.Image.ValueString(),
		Workdir: plan.Workdir.ValueString(), // "" when unknown: the default
		CPUs:    plan.CPUs.ValueInt64(),
		Memory:  plan.Memory.ValueString(),
	}
	if !plan.Entrypoint.IsUnknown() {
		resp.Diagnostics.Append(plan.Entrypoint.ElementsAs(ctx, &spec.Entrypoint, false)...)
	}
	if !plan.Command.IsUnknown() {
		resp.Diagnostics.Append(plan.Command.ElementsAs(ctx, &spec.Command, false)...)
	}
	resp.Diagnostics.Append(plan.Env.ElementsAs(ctx, &spec.Env, false)...)
	resp.Diagnostics.Append(plan.Labels.ElementsAs(ctx, &spec.Labels, false)...)
	attachmentsSpec(ctx, plan, &spec, &resp.Diagnostics)
	optionsSpec(ctx, plan, &spec, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	uuid := newUUID()
	spec.Labels = stampLabels(spec.Labels, uuid)
	plan.ResourceUUID = types.StringValue(uuid)

	// From here on, what exists under the name may be what this create made,
	// also if it fails or is cancelled: remove that, and nothing else.
	if err := r.client.CreateContainer(ctx, spec); err != nil {
		resp.Diagnostics.AddError("Creating container failed", err.Error())
		r.discard(ctx, name, uuid, &resp.Diagnostics)
		return
	}
	if plan.Running.ValueBool() {
		if err := r.client.StartContainer(ctx, name); err != nil {
			resp.Diagnostics.AddError("Starting container failed", err.Error())
			r.discard(ctx, name, uuid, &resp.Diagnostics)
			return
		}
	}
	r.read(ctx, name, plan, &resp.State, &resp.Diagnostics, func() {
		resp.Diagnostics.AddError("Creating container failed", "container "+name+" not found after creation")
	})
	if resp.Diagnostics.HasError() {
		r.discard(ctx, name, uuid, &resp.Diagnostics)
		resp.State.RemoveResource(ctx)
	}
}

// discard removes the container a failed create may have made, found by the
// uuid it was stamped with. A container of the name without it is not ours,
// and is left alone. It does not stop at the cancellation of ctx.
func (r *containerResource) discard(ctx context.Context, name, uuid string, diags *diag.Diagnostics) {
	ctx, cancel := cleanupContext(ctx)
	defer cancel()
	c, err := r.client.Container(ctx, name)
	switch {
	case err != nil:
		diags.AddWarning("Cleaning up container failed", fmt.Sprintf(
			"The failed create may have left container %s; looking it up failed: %s", name, err))
	case c == nil:
	case c.Labels[uuidLabel] != uuid:
		diags.AddWarning("Container left in place", fmt.Sprintf(
			"Container %s was not created by this operation, and was not removed.", name))
	default:
		if err := r.client.DeleteContainer(ctx, name); err != nil {
			diags.AddWarning("Cleaning up container failed", fmt.Sprintf(
				"The failed create left container %s; remove it with `container delete`: %s", name, err))
		}
	}
}

func (r *containerResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state containerModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	// Deleted outside Terraform: drop it from state so it is planned again.
	r.read(ctx, state.ID.ValueString(), state, &resp.State, &resp.Diagnostics, func() { resp.State.RemoveResource(ctx) })
	if state.ResourceUUID.IsNull() && !resp.State.Raw.IsNull() && !resp.Diagnostics.HasError() {
		resp.Diagnostics.AddWarning("Adopting a container by its observed identity", fmt.Sprintf(
			"The state of container %s has no resource_uuid (imported, or from before containers were stamped). "+
				"The container found under the name is taken as this resource's; its uuid label is recorded if it has one, "+
				"else it keeps matching by name.", state.ID.ValueString()))
	}
}

// Update starts or stops the container, or records an image or memory
// written differently but meaning the same; every other change replaces it.
func (r *containerResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state containerModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	name := plan.ID.ValueString()
	if !plan.Running.Equal(state.Running) {
		if !r.checkOwned(ctx, name, state.ResourceUUID, &resp.Diagnostics) {
			return
		}
		var err error
		if plan.Running.ValueBool() {
			err = r.client.StartContainer(ctx, name)
		} else {
			err = r.client.StopContainer(ctx, name)
		}
		if err != nil {
			resp.Diagnostics.AddError("Changing the container's state failed", err.Error())
			return
		}
	}
	r.read(ctx, name, plan, &resp.State, &resp.Diagnostics, func() {
		resp.Diagnostics.AddError("Changing the container's state failed", "container "+name+" not found")
	})
}

func (r *containerResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state containerModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c, err := r.client.Container(ctx, state.ID.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Reading container failed", err.Error())
		return
	}
	if c == nil {
		return // already gone
	}
	if !ownedBy(c, state.ResourceUUID) {
		resp.Diagnostics.AddError("Refusing to delete a container this resource did not create", fmt.Sprintf(
			"Container %s exists, but not the one created for this resource: it does not carry the label %s=%s. "+
				"It was left alone. If the resource is gone, remove it from state with `terraform state rm`.",
			c.Name, uuidLabel, state.ResourceUUID.ValueString()))
		return
	}
	if err := r.client.DeleteContainer(ctx, c.Name); err != nil {
		resp.Diagnostics.AddError("Deleting container failed", err.Error())
	}
}

func (r *containerResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), req.ID)...)
}

// read stores the named container in st, or calls missing if it does not
// exist. prior is the plan or state: values written differently from how
// the runtime reports them (image, memory, unset maps) are kept as written.
func (r *containerResource) read(ctx context.Context, name string, prior containerModel, st *tfsdk.State, diags *diag.Diagnostics, missing func()) {
	c, err := r.client.Container(ctx, name)
	if err != nil {
		diags.AddError("Reading container failed", err.Error())
		return
	}
	if c == nil {
		missing()
		return
	}
	if !ownedBy(c, prior.ResourceUUID) {
		// Deleted and created again under the name, by someone else: ours is gone.
		diags.AddWarning("Container replaced outside Terraform", fmt.Sprintf(
			"Container %s exists, but not the one created for this resource: it does not carry the label %s=%s. "+
				"It is left alone; this resource's container is treated as gone.", name, uuidLabel, prior.ResourceUUID.ValueString()))
		missing()
		return
	}
	m := containerValue(ctx, c, diags)
	m.Env = labelsValue(ctx, c.Env, prior.Env, diags)
	m.Labels = labelsValue(ctx, userLabels(c.Labels), prior.Labels, diags)
	if !prior.Image.IsNull() && !prior.Image.IsUnknown() {
		resolved, err := r.client.ImageName(ctx, prior.Image.ValueString())
		if err != nil {
			diags.AddError("Reading container failed", err.Error())
			return
		}
		if resolved == c.Image {
			m.Image = prior.Image
		}
	}
	if b, ok := parseSize(prior.Memory.ValueString()); ok && b == c.MemoryBytes {
		m.Memory = prior.Memory
	}
	keepWrittenOptions(prior, &m)
	keepWrittenEntrypoint(ctx, c, prior, &m, diags)
	diags.Append(st.Set(ctx, &m)...)
	keepEmptyCollections(ctx, st, &prior, diags)
}

// ownedBy reports whether c is the container of a resource with the uuid
// in state. A resource without one, imported explicitly or from before
// containers were stamped, matches by name.
func ownedBy(c *client.Container, uuid types.String) bool {
	return uuid.IsNull() || uuid.IsUnknown() || uuid.ValueString() == "" || c.Labels[uuidLabel] == uuid.ValueString()
}

// checkOwned reports whether the container named name exists and is the
// resource's, adding an error if not.
func (r *containerResource) checkOwned(ctx context.Context, name string, uuid types.String, diags *diag.Diagnostics) bool {
	c, err := r.client.Container(ctx, name)
	switch {
	case err != nil:
		diags.AddError("Reading container failed", err.Error())
	case c == nil:
		diags.AddError("Container not found", "container "+name+" does not exist")
	case !ownedBy(c, uuid):
		diags.AddError("Refusing to change a container this resource did not create", fmt.Sprintf(
			"Container %s exists, but not the one created for this resource: it does not carry the label %s=%s.",
			name, uuidLabel, uuid.ValueString()))
	default:
		return true
	}
	return false
}

// containerValue is the container as the runtime reports it: the image
// fully qualified, memory in the largest whole unit, empty maps and
// collections null.
func containerValue(ctx context.Context, c *client.Container, diags *diag.Diagnostics) containerModel {
	m := containerModel{
		ID:      types.StringValue(c.Name),
		Name:    types.StringValue(c.Name),
		Image:   types.StringValue(c.Image),
		Workdir: types.StringValue(c.Workdir),
		CPUs:    types.Int64Value(c.CPUs),
		Memory:  types.StringValue(formatSize(c.MemoryBytes)),
		Env:     labelsValue(ctx, c.Env, types.MapNull(types.StringType), diags),
		Labels:  labelsValue(ctx, c.Labels, types.MapNull(types.StringType), diags),
		Running: types.BoolValue(c.State == "running"),
		State:   types.StringValue(c.State),

		ResourceUUID: nullIfEmpty(c.Labels[uuidLabel]),
	}
	readAttachments(ctx, c, &m, diags)
	readOptions(ctx, c, &m, diags)
	var d diag.Diagnostics
	m.Entrypoint, m.Command = stringList(ctx, c.Entrypoint, diags), stringList(ctx, c.Command, diags)
	addresses := make([]addressModel, 0, len(c.Addresses))
	for _, a := range c.Addresses {
		addresses = append(addresses, addressModel{
			Network:     types.StringValue(a.Network),
			IPv4:        types.StringValue(a.IPv4),
			IPv4Gateway: types.StringValue(a.IPv4Gateway),
			IPv6:        types.StringValue(a.IPv6),
			MAC:         types.StringValue(a.MAC),
		})
	}
	m.Addresses, d = types.ListValueFrom(ctx, addressType, addresses)
	diags.Append(d...)
	return m
}

// parseSize reads a size like the runtime does: bytes with an optional
// binary K, M, G, T or P suffix.
func parseSize(s string) (int64, bool) {
	m := sizePattern.FindStringSubmatch(s)
	if m == nil {
		return 0, false
	}
	n, err := strconv.ParseInt(m[1], 10, 64)
	if err != nil {
		return 0, false
	}
	shift := map[string]uint{"": 0, "K": 10, "M": 20, "G": 30, "T": 40, "P": 50}[m[2]]
	if n > math.MaxInt64>>shift {
		return 0, false // overflows int64
	}
	return n << shift, true
}

// formatSize writes bytes in the largest unit that divides them.
func formatSize(b int64) string {
	for _, u := range []struct {
		suffix string
		shift  uint
	}{{"P", 50}, {"T", 40}, {"G", 30}, {"M", 20}, {"K", 10}} {
		if b != 0 && b%(1<<u.shift) == 0 {
			return fmt.Sprintf("%d%s", b>>u.shift, u.suffix)
		}
	}
	return strconv.FormatInt(b, 10)
}

// ModifyPlan replaces the container when image or memory change, but not
// when only their spelling does, e.g. `busybox:1.37` and
// `docker.io/library/busybox:1.37`, or `1G` and `1024M`: the new spelling is
// recorded in place. (Attribute plan modifiers cannot resolve images: they
// have no configured client.)
func (r *containerResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.State.Raw.IsNull() || req.Plan.Raw.IsNull() {
		return
	}
	var plan, state containerModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if !plan.Image.Equal(state.Image) {
		same := false
		if !plan.Image.IsUnknown() {
			a, err := r.client.ImageName(ctx, state.Image.ValueString())
			if err != nil {
				resp.Diagnostics.AddError("Resolving image failed", err.Error())
				return
			}
			b, err := r.client.ImageName(ctx, plan.Image.ValueString())
			if err != nil {
				resp.Diagnostics.AddError("Resolving image failed", err.Error())
				return
			}
			same = a == b
		}
		if !same {
			resp.RequiresReplace = append(resp.RequiresReplace, path.Root("image"))
		}
	}
	replaceChangedAttachments(ctx, plan, state, resp)
	replaceChangedOptions(ctx, plan, state, resp)
	if !plan.Memory.Equal(state.Memory) {
		a, okA := parseSize(state.Memory.ValueString())
		b, okB := parseSize(plan.Memory.ValueString())
		if !okA || !okB || a != b {
			resp.RequiresReplace = append(resp.RequiresReplace, path.Root("memory"))
		}
	}
	if len(resp.RequiresReplace) == 0 {
		keepObserved(ctx, plan, state, req.State, resp)
	}

}

// keepObserved keeps state and addresses as known when nothing changes.
// Terraform proposes null for unset nested attributes such as networks,
// which the framework takes for a change and so marks all computed values
// unknown; UseStateForUnknown restores networks, this restores the rest.
func keepObserved(ctx context.Context, plan, state containerModel, prior tfsdk.State, resp *resource.ModifyPlanResponse) {
	plan.State, plan.Addresses = state.State, state.Addresses
	unchanged := resp.Plan
	resp.Diagnostics.Append(unchanged.Set(ctx, &plan)...)
	if unchanged.Raw.Equal(prior.Raw) {
		resp.Plan = unchanged
	}
}

// keepWrittenEntrypoint splits the process at the entrypoint as written, if
// it still starts with it: the runtime reports only the whole process, which
// the client splits at the image's entrypoint.
func keepWrittenEntrypoint(ctx context.Context, c *client.Container, prior containerModel, m *containerModel, diags *diag.Diagnostics) {
	if prior.Entrypoint.IsNull() || prior.Entrypoint.IsUnknown() {
		return
	}
	var written []string
	diags.Append(prior.Entrypoint.ElementsAs(ctx, &written, false)...)
	ep, args := client.SplitProcess(append(slices.Clone(c.Entrypoint), c.Command...), written)
	if !slices.Equal(ep, written) {
		return
	}
	m.Entrypoint, m.Command = stringList(ctx, ep, diags), stringList(ctx, args, diags)
}
