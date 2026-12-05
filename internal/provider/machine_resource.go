package provider

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/boolplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/thorstenpfister/terraform-provider-espalier/internal/client"
)

type machineResource struct {
	client client.Client
}

type machineModel struct {
	ID             types.String `tfsdk:"id"`
	Name           types.String `tfsdk:"name"`
	Image          types.String `tfsdk:"image"`
	Platform       types.String `tfsdk:"platform"`
	User           types.String `tfsdk:"user"`
	UID            types.Int64  `tfsdk:"uid"`
	GID            types.Int64  `tfsdk:"gid"`
	Home           types.String `tfsdk:"home"`
	Scheme         types.String `tfsdk:"scheme"`
	Default        types.Bool   `tfsdk:"default"`
	CPUs           types.Int64  `tfsdk:"cpus"`
	Memory         types.String `tfsdk:"memory"`
	HomeMount      types.String `tfsdk:"home_mount"`
	Virtualization types.Bool   `tfsdk:"virtualization"`
	Kernel         types.String `tfsdk:"kernel"`
	Running        types.Bool   `tfsdk:"running"`
	Status         types.String `tfsdk:"status"`
	IPAddress      types.String `tfsdk:"ip_address"`
	Digest         types.String `tfsdk:"digest"`
	DiskSize       types.Int64  `tfsdk:"disk_size"`
	ContainerID    types.String `tfsdk:"container_id"`
	Created        types.String `tfsdk:"created"`
}

var (
	_ resource.ResourceWithConfigure      = &machineResource{}
	_ resource.ResourceWithImportState    = &machineResource{}
	_ resource.ResourceWithModifyPlan     = &machineResource{}
	_ resource.ResourceWithValidateConfig = &machineResource{}
)

// NewMachineResource returns the espalier_machine resource.
func NewMachineResource() resource.Resource { return &machineResource{} }

func (r *machineResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_machine"
}

func (r *machineResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	known := []planmodifier.String{stringplanmodifier.UseStateForUnknown()}
	account := []planmodifier.String{stringplanmodifier.RequiresReplaceIfConfigured(), stringplanmodifier.UseStateForUnknown()}
	accountID := []planmodifier.Int64{int64planmodifier.RequiresReplaceIfConfigured(), int64planmodifier.UseStateForUnknown()}
	resp.Schema = schema.Schema{
		MarkdownDescription: "A container machine (`container machine create`): a long-lived Linux VM made from an " +
			"image, with an account for a host user, whose home directory is not mounted (`home_mount`). Changing the image, platform " +
			"or account replaces it; the settings (`cpus`, `memory`, `home_mount`, `virtualization`, `kernel`) change " +
			"in place and restart a running machine. A new machine is created with its settings and boots only " +
			"if `running`.\n\n" +
			"This fork only creates bounded machines that do not share the host's home directory: `cpus` (at most 4), " +
			"`memory` (1G to 8G) and `home_mount` (`none`) are required, and nested `virtualization` is not allowed. " +
			"It never adopts a machine that exists already: creating one under a name in use fails. A machine has no " +
			"labels, so its identity is `container_id` and `created`, recorded when it is created; it is only " +
			"deleted or changed while they still match. Importing is the explicit way to adopt a machine.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{MarkdownDescription: "The machine's name.", Computed: true, PlanModifiers: known},
			"name": schema.StringAttribute{
				MarkdownDescription: "Name of the machine.",
				Required:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"image": schema.StringAttribute{
				MarkdownDescription: "Image reference, resolved like `espalier_image`'s `name`; pulled if missing.",
				Required:            true, // replaced in ModifyPlan
			},
			"platform": schema.StringAttribute{
				MarkdownDescription: "Platform of a multi-platform image (`os/arch[/variant]`). Defaults to `linux/arm64`.",
				Optional:            true,
				Computed:            true,
				PlanModifiers:       known, // replaced in ModifyPlan
			},
			"user": schema.StringAttribute{
				MarkdownDescription: "Account name in the machine. Defaults to the host user's.",
				Optional:            true, Computed: true, PlanModifiers: account,
			},
			"uid": schema.Int64Attribute{
				MarkdownDescription: "Account user ID. Defaults to the host user's.",
				Optional:            true, Computed: true, PlanModifiers: accountID,
			},
			"gid": schema.Int64Attribute{
				MarkdownDescription: "Account group ID. Defaults to the host user's.",
				Optional:            true, Computed: true, PlanModifiers: accountID,
			},
			"home": schema.StringAttribute{
				MarkdownDescription: "Home directory of the account. Defaults to `/home/<user>`.",
				Optional:            true, Computed: true, PlanModifiers: account,
				Validators: []validator.String{absolutePath},
			},
			"scheme": schema.StringAttribute{
				MarkdownDescription: "Registry scheme, `http` or `https`, for pulling the image. Defaults to `https`. " +
					"Only used when pulling: not recorded, and changing it does nothing.",
				Optional:   true,
				Validators: []validator.String{stringvalidator.OneOf("http", "https")},
			},
			"default": schema.BoolAttribute{
				MarkdownDescription: "Whether this is the default machine, which `container machine` commands use without " +
					"`--name`. Only reported: this provider never changes the default machine, though the runtime " +
					"makes the first machine on a host its default.",
				Computed:      true,
				PlanModifiers: []planmodifier.Bool{boolplanmodifier.UseStateForUnknown()},
			},
			"cpus": schema.Int64Attribute{
				MarkdownDescription: "Number of CPUs, from 1 to 4. Required: this fork only creates bounded machines.",
				Required:            true,
			},
			"memory": schema.StringAttribute{
				MarkdownDescription: "Memory, from `1G` to `8G`, with an optional `K`, `M`, `G`, `T` or `P` suffix. " +
					"Required: this fork only creates bounded machines.",
				Required: true,
				Validators: []validator.String{
					stringvalidator.RegexMatches(sizePattern, "must be a number of bytes with an optional K, M, G, T or P suffix"),
				},
			},
			"home_mount": schema.StringAttribute{
				MarkdownDescription: "How the host user's home directory is mounted. Required, and only `none` is allowed: " +
					"the runtime's default, `rw`, would give the machine write access to the host user's whole home " +
					"directory, so this fork makes the choice explicit and refuses the others.",
				Required: true,
			},
			"virtualization": schema.BoolAttribute{
				MarkdownDescription: "Nested virtualization. Only `false` is allowed; leave it out to keep it off.",
				Optional:            true,
			},
			"kernel": schema.StringAttribute{
				MarkdownDescription: "Absolute path of a custom kernel. The runtime does not report it, so changes made " +
					"outside Terraform go unnoticed; removing it replaces the machine, as it cannot be reset.",
				Optional:   true,
				Validators: []validator.String{absolutePath},
			},
			"running": schema.BoolAttribute{
				MarkdownDescription: "Whether the machine should run. Changes start or stop it in place; a machine " +
					"stopped outside Terraform is started again. Defaults to `true`.",
				Optional: true,
				Computed: true,
				Default:  booldefault.StaticBool(true),
			},
			"status": schema.StringAttribute{MarkdownDescription: "Status as the runtime reports it, e.g. `running`.", Computed: true},
			"ip_address": schema.StringAttribute{
				MarkdownDescription: "IP address of the running machine; it may change when the machine restarts.",
				Computed:            true,
			},
			"digest":    schema.StringAttribute{MarkdownDescription: "Digest of the image.", Computed: true, PlanModifiers: known},
			"disk_size": schema.Int64Attribute{MarkdownDescription: "Disk space the machine uses, in bytes.", Computed: true},
			"container_id": schema.StringAttribute{
				MarkdownDescription: "Identifier of the machine's own container, e.g. `dev-b5a446`, which a machine of the same " +
					"name created later does not share.",
				Computed: true, PlanModifiers: known,
			},
			"created": schema.StringAttribute{
				MarkdownDescription: "When the machine was created, as the runtime reports it.",
				Computed:            true, PlanModifiers: known,
			},
		},
	}
	resp.Schema.Attributes = withSchemaRules(resp.Schema.Attributes)
}

func (r *machineResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var cfg machineModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() {
		return
	}
	checkMachinePolicy(cfg, &resp.Diagnostics)
}

func (r *machineResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.client = clientFrom(req.ProviderData, &resp.Diagnostics)
}

func (r *machineResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan machineModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	// Values unknown when the configuration was validated are known now.
	checkMachinePolicy(plan, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	name := plan.Name.ValueString()
	existing, err := r.client.Machine(ctx, name)
	if err != nil {
		resp.Diagnostics.AddError("Reading machine failed", err.Error())
		return
	}
	if existing != nil {
		resp.Diagnostics.AddError("Machine already exists", fmt.Sprintf(
			"A machine named %s exists already and is not managed by Terraform. This provider never adopts one: "+
				"choose another name, or import it explicitly with `terraform import`.", name))
		return
	}
	spec := client.MachineSpec{
		Name:     name,
		Image:    plan.Image.ValueString(),
		Platform: plan.Platform.ValueString(), // "" when unknown: the default
		User:     plan.User.ValueString(),
		Home:     plan.Home.ValueString(),
		Scheme:   plan.Scheme.ValueString(),
		// Created with its settings, so it needs no restart to apply them.
		Settings: changedSettings(plan, machineModel{}),
		Boot:     plan.Running.ValueBool(),
	}
	if !plan.UID.IsUnknown() {
		spec.UID = plan.UID.ValueInt64Pointer()
	}
	if !plan.GID.IsUnknown() {
		spec.GID = plan.GID.ValueInt64Pointer()
	}
	// Machines have no labels: what this create made is told by its creation
	// time. The runtime stamps whole seconds.
	began := time.Now().Truncate(time.Second)
	if err := r.client.CreateMachine(ctx, spec); err != nil {
		resp.Diagnostics.AddError("Creating machine failed", err.Error())
		if nameTaken(err) {
			// A machine of the name appeared since the check: not ours, whatever
			// its creation time says.
			resp.Diagnostics.AddWarning("Machine left in place", fmt.Sprintf(
				"The runtime refused the name %s as taken; the machine there was not created by this operation, and was not removed.", name))
			return
		}
		r.discard(ctx, name, began, &resp.Diagnostics)
		return
	}
	m, err := r.client.Machine(ctx, name)
	switch {
	case err != nil:
		resp.Diagnostics.AddError("Reading machine failed", err.Error())
		r.discard(ctx, name, began, &resp.Diagnostics)
		return
	case m == nil:
		resp.Diagnostics.AddError("Creating machine failed", "machine "+name+" not found after creation")
		return
	case !madeSince(m, began):
		resp.Diagnostics.AddError("Creating machine failed", fmt.Sprintf(
			"Machine %s was not created by this operation (created %q, started %s): it was left alone.",
			name, m.Created, began.Format(time.RFC3339)))
		return
	}
	r.read(ctx, name, plan, &resp.State, &resp.Diagnostics, func() {
		resp.Diagnostics.AddError("Creating machine failed", "machine "+name+" not found after creation")
	})
	if resp.Diagnostics.HasError() {
		r.discard(ctx, name, began, &resp.Diagnostics)
		resp.State.RemoveResource(ctx)
	}
}

// nameTaken reports whether the runtime's error says the machine's name is in
// use, rather than that something failed after it made the machine.
func nameTaken(err error) bool {
	text := strings.ToLower(err.Error())
	for _, s := range []string{"already exists", "already in use", "name conflict", "name is taken"} {
		if strings.Contains(text, s) {
			return true
		}
	}
	return false
}

// madeSince reports whether the machine was created at or after began.
func madeSince(m *client.Machine, began time.Time) bool {
	created, err := time.Parse(time.RFC3339, m.Created)
	return err == nil && !created.Before(began)
}

// discard removes the machine a failed create may have made: one of the name
// created since the create began. An older one is not ours, and is left
// alone. It does not stop at the cancellation of ctx.
func (r *machineResource) discard(ctx context.Context, name string, began time.Time, diags *diag.Diagnostics) {
	ctx, cancel := cleanupContext(ctx)
	defer cancel()
	m, err := r.client.Machine(ctx, name)
	switch {
	case err != nil:
		diags.AddWarning("Cleaning up machine failed", fmt.Sprintf(
			"The failed create may have left machine %s; looking it up failed: %s", name, err))
	case m == nil:
	case !madeSince(m, began):
		diags.AddWarning("Machine left in place", fmt.Sprintf(
			"Machine %s was not created by this operation, and was not removed.", name))
	default:
		if err := r.client.DeleteMachine(ctx, name); err != nil {
			diags.AddWarning("Cleaning up machine failed", fmt.Sprintf(
				"The failed create left machine %s; remove it with `container machine delete`: %s", name, err))
		}
	}
}

// sameMachine reports whether m is the machine of a resource with this
// identity in state. A resource without one, imported explicitly or from
// before machines were identified, matches by name.
func sameMachine(m *client.Machine, state machineModel) bool {
	if state.Created.IsNull() || state.Created.IsUnknown() || state.Created.ValueString() == "" {
		return true
	}
	if m.Created != state.Created.ValueString() {
		return false
	}
	id := state.ContainerID.ValueString()
	return id == "" || m.ContainerID == id
}

func (r *machineResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state machineModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	r.read(ctx, state.ID.ValueString(), state, &resp.State, &resp.Diagnostics, func() { resp.State.RemoveResource(ctx) })
	if state.Created.IsNull() && !resp.State.Raw.IsNull() && !resp.Diagnostics.HasError() {
		resp.Diagnostics.AddWarning("Adopting a machine by its observed identity", fmt.Sprintf(
			"The state of machine %s has no created/container_id identity (imported, or from before machines were identified). "+
				"The machine found under the name is taken as this resource's, and its identity is recorded now.", state.ID.ValueString()))
	}
}

// Update applies changed settings (restarting a running machine), and starts
// or stops it.
func (r *machineResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state machineModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	name := plan.ID.ValueString()
	if !r.checkOwned(ctx, name, state, &resp.Diagnostics) {
		return
	}
	running, wantRunning := state.Status.ValueString() == "running", plan.Running.ValueBool()
	if settings := changedSettings(plan, state); settings != (client.MachineSettings{}) {
		resp.Diagnostics.Append(r.apply(ctx, name, settings, running && wantRunning)...)
		running = running && wantRunning
	}
	if !resp.Diagnostics.HasError() && running != wantRunning {
		var err error
		if wantRunning {
			err = r.client.StartMachine(ctx, name)
		} else {
			err = r.client.StopMachine(ctx, name)
		}
		if err != nil {
			resp.Diagnostics.AddError("Changing the machine's state failed", err.Error())
		}
	}
	r.read(ctx, name, plan, &resp.State, &resp.Diagnostics, func() {
		resp.Diagnostics.AddError("Updating machine failed", "machine "+name+" not found")
	})
}

func (r *machineResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state machineModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	m, err := r.client.Machine(ctx, state.ID.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Reading machine failed", err.Error())
		return
	}
	if m == nil {
		return // already gone
	}
	if !sameMachine(m, state) {
		resp.Diagnostics.AddError("Refusing to delete a machine this resource did not create", fmt.Sprintf(
			"Machine %s exists, but not the one created for this resource (created %s, container %s; now created %s, container %s). "+
				"It was left alone. If the resource is gone, remove it from state with `terraform state rm`.",
			m.Name, state.Created.ValueString(), state.ContainerID.ValueString(), m.Created, m.ContainerID))
		return
	}
	if err := r.client.DeleteMachine(ctx, m.Name); err != nil {
		resp.Diagnostics.AddError("Deleting machine failed", err.Error())
	}
}

func (r *machineResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), req.ID)...)
}

// ModifyPlan replaces the machine when image or platform change, but not
// when only their spelling does, and when a kernel is removed, which the
// runtime cannot reset.
func (r *machineResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.State.Raw.IsNull() || req.Plan.Raw.IsNull() {
		return
	}
	var plan, state machineModel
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
	if !plan.Platform.Equal(state.Platform) && (plan.Platform.IsUnknown() || !samePlatform(plan.Platform.ValueString(), state.Platform.ValueString())) {
		resp.RequiresReplace = append(resp.RequiresReplace, path.Root("platform"))
	}
	if plan.Kernel.IsNull() && !state.Kernel.IsNull() {
		resp.RequiresReplace = append(resp.RequiresReplace, path.Root("kernel"))
	}
}

// checkOwned reports whether the machine named name exists and is the
// resource's, adding an error if not.
func (r *machineResource) checkOwned(ctx context.Context, name string, state machineModel, diags *diag.Diagnostics) bool {
	m, err := r.client.Machine(ctx, name)
	switch {
	case err != nil:
		diags.AddError("Reading machine failed", err.Error())
	case m == nil:
		diags.AddError("Machine not found", "machine "+name+" does not exist")
	case !sameMachine(m, state):
		diags.AddError("Refusing to change a machine this resource did not create", fmt.Sprintf(
			"Machine %s exists, but not the one created for this resource (created %s, container %s; now created %s, container %s).",
			name, state.Created.ValueString(), state.ContainerID.ValueString(), m.Created, m.ContainerID))
	default:
		return true
	}
	return false
}

// checkMachinePolicy rejects what this fork does not allow of a machine (see
// policy.go). Values not yet known are skipped, so it runs on the
// configuration and again on the plan, once they are.
func checkMachinePolicy(m machineModel, diags *diag.Diagnostics) {
	if !m.CPUs.IsUnknown() && (m.CPUs.IsNull() || m.CPUs.ValueInt64() < 1 || m.CPUs.ValueInt64() > maxCPUs) {
		diags.AddAttributeError(path.Root("cpus"), "Invalid cpus",
			fmt.Sprintf("cpus must be set, between 1 and %d: this provider only creates machines of bounded size.", maxCPUs))
	}
	if !m.Memory.IsUnknown() && m.Memory.IsNull() {
		diags.AddAttributeError(path.Root("memory"), "Invalid memory", "memory must be set: this provider only creates machines of bounded size.")
	}
	checkMemory(path.Root("memory"), m.Memory, 1<<30, diags)
	if !m.HomeMount.IsUnknown() && m.HomeMount.ValueString() != "none" {
		diags.AddAttributeError(path.Root("home_mount"), "home_mount must be \"none\"", fmt.Sprintf(
			"home_mount must be set to \"none\", not %q: the runtime's default, \"rw\", would give the machine write access "+
				"to the host user's home directory, and this provider never shares it.", m.HomeMount.ValueString()))
	}
	if m.Virtualization.ValueBool() {
		diags.AddAttributeError(path.Root("virtualization"), "Nested virtualization is not allowed",
			"virtualization must be false or left out: this provider never enables nested virtualization.")
	}
}

// apply changes settings and, if restart, restarts the machine so they take
// effect.
func (r *machineResource) apply(ctx context.Context, name string, s client.MachineSettings, restart bool) diag.Diagnostics {
	var diags diag.Diagnostics
	if err := r.client.SetMachine(ctx, name, s); err != nil {
		diags.AddError("Changing machine settings failed", err.Error())
		return diags
	}
	if !restart {
		return diags
	}
	if err := r.client.StopMachine(ctx, name); err != nil {
		diags.AddError("Restarting machine failed", err.Error())
		return diags
	}
	if err := r.client.StartMachine(ctx, name); err != nil {
		diags.AddError("Restarting machine failed", err.Error())
	}
	return diags
}

// changedSettings are the settings in plan that differ in meaning from
// prior; unknown values (not configured) are left as they are.
func changedSettings(plan, prior machineModel) client.MachineSettings {
	var s client.MachineSettings
	if !plan.CPUs.IsUnknown() && !plan.CPUs.IsNull() && !plan.CPUs.Equal(prior.CPUs) {
		s.CPUs = plan.CPUs.ValueInt64()
	}
	if !plan.Memory.IsUnknown() && !plan.Memory.IsNull() && !sameSize(plan.Memory.ValueString(), prior.Memory.ValueString()) {
		s.Memory = plan.Memory.ValueString()
	}
	if !plan.HomeMount.IsUnknown() && !plan.HomeMount.IsNull() && !plan.HomeMount.Equal(prior.HomeMount) {
		s.HomeMount = plan.HomeMount.ValueString()
	}
	// Unset means off, but only worth sending once it was on.
	if plan.Virtualization.ValueBool() != prior.Virtualization.ValueBool() {
		on := plan.Virtualization.ValueBool()
		s.Virtualization = &on
	}
	if !plan.Kernel.IsNull() && !plan.Kernel.Equal(prior.Kernel) {
		s.Kernel = plan.Kernel.ValueString()
	}
	return s
}

// read stores the named machine in st, or calls missing if it does not
// exist. prior is the plan or state: values written differently from how
// the runtime reports them are kept as written, and those it does not
// report (scheme, virtualization, kernel) are kept.
func (r *machineResource) read(ctx context.Context, name string, prior machineModel, st *tfsdk.State, diags *diag.Diagnostics, missing func()) {
	m, err := r.client.Machine(ctx, name)
	if err != nil {
		diags.AddError("Reading machine failed", err.Error())
		return
	}
	if m == nil {
		missing()
		return
	}
	if !sameMachine(m, prior) {
		// Deleted and created again under the name, by someone else: ours is gone.
		diags.AddWarning("Machine replaced outside Terraform", fmt.Sprintf(
			"Machine %s exists, but not the one created for this resource (created %s, container %s; now created %s, container %s). "+
				"It is left alone; this resource's machine is treated as gone.",
			name, prior.Created.ValueString(), prior.ContainerID.ValueString(), m.Created, m.ContainerID))
		missing()
		return
	}
	v := machineValue(m)
	v.Scheme, v.Virtualization, v.Kernel = prior.Scheme, prior.Virtualization, prior.Kernel
	if !prior.Image.IsNull() && !prior.Image.IsUnknown() {
		resolved, err := r.client.ImageName(ctx, prior.Image.ValueString())
		if err != nil {
			diags.AddError("Reading machine failed", err.Error())
			return
		}
		if resolved == m.Image {
			v.Image = prior.Image
		}
	}
	if samePlatform(prior.Platform.ValueString(), m.Platform) {
		v.Platform = prior.Platform
	}
	if sameSize(prior.Memory.ValueString(), v.Memory.ValueString()) {
		v.Memory = prior.Memory
	}
	diags.Append(st.Set(ctx, &v)...)
}

// machineValue is the machine as the runtime reports it; scheme,
// virtualization and kernel are not reported and stay null.
func machineValue(m *client.Machine) machineModel {
	return machineModel{
		ID:             types.StringValue(m.Name),
		Name:           types.StringValue(m.Name),
		Image:          types.StringValue(m.Image),
		Platform:       types.StringValue(m.Platform),
		User:           types.StringValue(m.User),
		UID:            types.Int64Value(m.UID),
		GID:            types.Int64Value(m.GID),
		Home:           types.StringValue(m.Home),
		Scheme:         types.StringNull(),
		Default:        types.BoolValue(m.Default),
		CPUs:           types.Int64Value(m.CPUs),
		Memory:         types.StringValue(formatSize(m.MemoryBytes)),
		HomeMount:      types.StringValue(m.HomeMount),
		Virtualization: types.BoolNull(),
		Kernel:         types.StringNull(),
		Running:        types.BoolValue(m.Status == "running"),
		Status:         types.StringValue(m.Status),
		IPAddress:      nullIfEmpty(m.IPAddress),
		Digest:         types.StringValue(m.Digest),
		DiskSize:       types.Int64Value(m.DiskSize),
		ContainerID:    nullIfEmpty(m.ContainerID),
		Created:        nullIfEmpty(m.Created),
	}
}
