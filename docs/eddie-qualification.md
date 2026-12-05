# Eddie qualification of the fork

This soft fork of [thorstenpfister/terraform-provider-espalier](https://github.com/thorstenpfister/terraform-provider-espalier)
is qualified for one use only: an **operator-attended, Eddie-local, transient Linux guest**
(eejd/terraform-provider-espalier#1, part of eejd/hive-ecosystem#933). It qualifies the resources
`espalier_image`, `espalier_container` and `espalier_machine`, for **Linux guests**. Nothing here
is a macOS GUI VM path. No acceptance test (they need a live runtime and are skipped without
`TF_ACC`) was run for this change; everything below was verified against fake runtimes.

## Basis

| | |
|---|---|
| Upstream release | `v0.1.0` (annotated tag object `af2d7da99a7f195480a7ab67f4dba1a2e0cfe575`) |
| Upstream commit | `acb6f3b8f61b72d8327bb83b3d797417e1431d63` |
| Branch | `fix/eddie-qualification-hardening`, cut from that commit; integrated into `local` by merge (`--no-ff`) |
| Provider version string | `0.1.0-local01` |
| Tested `container` CLI | `1.7.1` (`testedCLIVersion` in `internal/provider/provider.go`) |
| Go toolchain used | `go1.27.4` (`go.mod` requires 1.25.8) |

## Reproducible build (darwin/arm64)

```sh
CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 \
  go build -trimpath -ldflags "-s -w -X main.version=0.1.0-local01" -o terraform-provider-espalier .
# or: make build-eddie
```

`main.version` is what `main.go` hands to the provider (`resp.Version`); goreleaser sets it the same
way. Two builds with the same toolchain and module cache produced the same SHA-256.

## What the fork enforces

Fixed policy, not configuration (`internal/provider/policy.go`):

| Area | Rule |
|---|---|
| Machine `home_mount` | Required, and must be `none`. Upstream defaults to `rw`, which gives the machine write access to the host user's whole home directory; the fork makes the choice explicit and refuses `rw`/`ro`. |
| Machine size | `cpus` required, 1 to 4; `memory` required, `1G` to `8G`. |
| Machine `virtualization` | Only `false` or unset. |
| Machine default | `default` is read-only. The provider never makes a machine the default (`machine set-default` and `--set-default` are removed from the client). Note the runtime itself makes the *first* machine on a host its default. |
| Container size | `cpus` required, 1 to 4; `memory` required, `1M` to `8G`. |
| Container mounts | `bind` mounts are rejected (this includes the host home directory and socket files); a `volume` mount's source must be a volume name, not a path. |
| Container sockets and agent | `ssh = true` and `publish_sockets` are rejected. |
| Container ports | `host_ip` is required and must be `127.0.0.1` or `::1`: no wildcard, no LAN address. |
| Container capabilities | `cap_add` is rejected (`cap_drop` is allowed). |
| Container labels | `owner` and `espalier.resource-uuid` are reserved for the provider. |
| Unknown values | The same checks run again when Create sees the planned, now known values. |

### Provenance, collision and cleanup

* **Create never adopts.** An object of the same kind and name that is not tracked in state makes
  Create fail before the runtime is changed: container, machine and image (an image already on the
  host under the resolved reference).
* **Containers** are stamped at create with `owner=espalier-hive` and `espalier.resource-uuid=<uuid>`
  (also recorded as `resource_uuid` in state). Read, Update and Delete act only on a container that
  still carries the uuid. If another container took the name, Read drops the resource from state with
  a warning, and Delete refuses.
* **Machines** have no labels. Create records the runtime's `containerId` and `createdDate` in state
  (`container_id`, `created`). Read, Update and Delete act only while both match; otherwise Read drops
  the resource from state and Delete refuses.
* **Images** are identified by the `digest` pulled. Delete refuses an image whose digest changed;
  Read drops the resource from state with a warning.
* **Import is explicit adoption.** A state without an identity (import) takes over the identity it
  finds and matches by name.
* **Partial or cancelled create.** After a failed (or cancelled) create, cleanup runs with a context
  that is not cancelled, and removes only what this create made: a container carrying this create's
  uuid, a machine created at or after the create began, an image that was absent before the pull.
  Anything else of that name is left alone, with a warning. A container that fails to start is removed
  rather than recorded.
* **A refused name is never cleaned up.** If the runtime says the name is taken when a machine is
  created (a machine appeared after the existence check), nothing is deleted, whatever its creation time.
* **Adopting an identity warns.** A Read of a state without identity (import, or older state) adds a
  warning, and records the identity it finds; a container without a uuid label keeps matching by name.
* **Repeated destroy** is a no-op: an object already gone is not an error and nothing is deleted.

### Secrets

`env` is `Sensitive` (resource and data source). Every error from the CLI goes through
`client.ExitError`, whose text redacts the values of `--env`/`-e`, `--build-arg`, `--password`,
`--registry-password`, `--token` and `--secret`, hides the process (entrypoint and command) of a
created container, and scrubs those values, and the values passed in the environment of the CLI
(`client.WithEnv`), from standard error (`internal/client/redact.go`). Values shorter than four
characters are only redacted in argument lists. Sizes that overflow int64 (e.g. `17179869188G`) are
refused rather than wrapped.

### Global defaults and builders

The selected resources call no command that sets a default machine, a default or global property, a
builder, a kernel or a DNS domain. The only such calls left in the client belong to resources outside
the selection (below).

## Deferred audit follow-ups (not used by the trial, untouched)

Not qualified and not to be used on Eddie until audited:

* `espalier_cluster` and `espalier_image_build`, including the provider's `builder` block
  (`builder start`/`stop`, which changes the runtime's builder), build secrets, build `ssh`.
* `espalier_image_tag`, `espalier_network`, `espalier_volume`: provenance, collision and cleanup
  behave as upstream.
* Container options this fork does not restrict: `rosetta`, `virtualization`, custom `kernel`,
  `init_image`, `runtime`, DNS, `networks`, `read_only_paths`/`masked_paths`.
* Machine `kernel` (a host path) and `platform`.
* All data sources (read-only; `espalier_container`'s `env` is marked sensitive).
* Registry credentials: logins are not managed by the provider.

## To confirm on the admitted Eddie fixture (not checked here)

* `containerId` of `container machine inspect` stays the same across stop/start (the machine
  identity treats a change as a different machine; the failure mode is a refusal, never a deletion).
* `createdDate` is reported with one-second resolution (as in the 1.7.1 fixture), and `container
  create --publish "[::1]:host:ctr"` accepts bracketed IPv6.
* Inventory before and after a full apply and destroy shows unrelated containers, machines, images
  and the default machine unchanged.

## Tests

`go test ./... && go vet ./...` from the repository root. The fake-runtime tests
(`internal/provider/fake_runtime_test.go`, `provenance_test.go`, `policy_test.go`) cover foreign
same-name objects of each kind, partial create and cleanup, cancellation mid-create, repeated
destroy, `home_mount` and size validation, mount/ssh/socket/port/capability rejection, and secret
redaction. `internal/client/redact_test.go` covers the redaction helper.
