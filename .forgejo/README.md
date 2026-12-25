# Forgejo Actions

The workflows in this directory are frozen entry points into the reusable
workflows of `BeyondandSharp/action-template`:

| Entry | Trigger | What it does |
|---|---|---|
| `workflows/docker-publish.yml` | tag push `v*.*.*` / `*.*.*` | builds and pushes the container images |
| `workflows/docker-publish-manual.yml` | manual | same, for an existing tag (`dry_run` only verifies) |
| `workflows/docker-promote.yml` | push to `main`/`master` | promotes the latest tag's staging images to the floating tags |
| `workflows/release.yml` | tag push | preflight, builds the assets, creates the Release |
| `workflows/release-manual.yml` | manual | same, for an existing tag (`dry_run` only verifies) |
| `workflows/release-promote.yml` | push to `main`/`master` | turns the latest tag's pre-release into a release |
| `workflows/release-delete.yml` | tag deleted | deletes the Release of that tag |

Copy them once. Updating the Action itself (jobs, retries, tagging rules) is a
push to the template repository; the only edit meant to happen here is the
trigger list of the promote entries (see `RELEASE_BRANCHES`).

## Repository settings

- Settings → Actions: enable Actions.
- The runner must support reusable workflows. The template repository is
  private, so the runner needs `FORGEJO_ACTIONS_TOKEN` (fetch the workflow) and
  a read-only `ACTION_TOKEN` (checkout of the Action programs), or the template
  repository has to be public.
- The docker jobs run in `docker:dind`, so the runner needs
  `container.privileged: true`. The build stages cross-compile with x86_64
  hosted musl toolchains, so the builder has to be x86_64.

## Variables

| Name | Value | Note |
|---|---|---|
| `DOCKER_VARIANTS` | the three lines below | **required**: the built-in default table looks for `Dockerfile.trixie-slim`, which does not exist |
| `RELEASE_BRANCHES` | `dev` | tags on `dev` are skipped unless `dev` is allowed; the two promote entries also need `dev` in their `branches:` list |
| `RELEASE_TO_GITHUB`, `RELEASE_ASSETS_TO_GITHUB` | `false` | publish on Forgejo only |
| `RELEASE_JOB_PACKAGES` | `zip gcc-mingw-w64-x86-64 g++-mingw-w64-x86-64 gcc-mingw-w64-i686 g++-mingw-w64-i686` | Windows cross compilers; `prepare.sh` installs them through `ensure-tools` when they are missing |
| `DOCKER_MAX_PARALLELISM` | *(unset)* | BuildKit runs the platforms of a variant at the same time; the runner has 2 CPUs and about 4 GB of memory, so the Action caps it at 2 by default. Set a positive integer to change it, `0` for no cap |

```
DOCKER_VARIANTS: |
  alpine|Dockerfile.alpine||-alpine|false||linux/amd64,linux/arm64,linux/arm/v7,linux/arm/v6,linux/riscv64
  trixie|Dockerfile.trixie||-trixie|true||linux/amd64,linux/arm64,linux/arm/v7,linux/riscv64
  agent|Dockerfile.agent||-agent|false||linux/amd64,linux/arm64,linux/arm/v7,linux/arm/v6,linux/riscv64
```

The platform list mirrors the upstream image (`linux/amd64`, `linux/arm64`,
`linux/arm/v7`, `linux/arm/v6`, `linux/riscv64`). `nginx:trixie` has no
`arm/v6` manifest, so the Debian variant drops it.

`Dockerfile.agent` builds the remote-agent variant (tags like
`0.1.0-dev-agent`): the standalone agent from `cmd/agent` plus the nginx it
manages, with no UI, no database and no user accounts. The controller pushes
sites, certificates and reloads to it over the agent API. It exposes 80, 443
and 9000 (the agent), keeps `/etc/nginx` (sites and the certificates it
receives under `ssl/`), `/etc/nginx-ui` (the node's `app.ini`) and
`/var/log/nginx`, and refuses to start until `app.ini` with the node name and
secret from the controller is mounted:

```yaml
services:
  agent:
    image: beyondandsharp/nginx-ui-lite:0.1.0-dev-agent
    restart: unless-stopped
    ports: ["80:80", "443:443", "9000:9000"]
    volumes:
      - ./nginx:/etc/nginx
      - ./nginx-ui:/etc/nginx-ui
      - ./logs/nginx:/var/log/nginx
```

An empty `/etc/nginx` volume is seeded from the image template on first start.
The agent has no UI and does not serve the controller's web interface.

The container images are Linux only; there is no Windows container image. A
Windows agent runs as a native service and is installed with
`scripts/install-agent-windows.ps1` (see README.md).

It runs on `nginx:alpine-slim`. Only the njs and image-filter dynamic modules are
kept, copied from `nginx:alpine`; geoip, xslt and acme are not in the image. As
on the full image none of them is loaded until a configuration adds a
`load_module` line.

`Dockerfile.alpine` and `Dockerfile.trixie` build the image from source: the
frontend, a statically linked `nginx-ui` cross-compiled for the target
platform, and the bundled DNS-01 plugin. The repository `Dockerfile` stays the
image definition for a prepared build context and is not used by these
workflows.

Both variants take their endpoints from the build arguments the Action
injects, and keep the image's own defaults when an argument is empty:

| Build argument | Comes from | Used for |
|---|---|---|
| `NPM_REGISTRY` | `NPM_PROXY` (when it is a registry) | `npm install -g bun`, `bun install` |
| `GOPROXY` | `GOPROXY` | `go mod download` and the Go builds |
| `APK_PROXY` | `APK_REPO`, else the apt mirror | `apk add` in the Alpine image (`<root>/alpine/v<major>.<minor>/{main,community}`) |
| `APT_PROXY` | `APT_PROXY` (when it is a mirror) | `apt-get` in the Debian image (`<root>/debian` for the image's suite) |
| `MUSL_CC_BASE_URL` | `DOCKER_BUILD_ARGS` | the musl cross toolchain download (musl.cc when unset) |

Downloads without a mirror variable (the musl toolchains, s6-overlay from
GitHub) follow the `HTTP_PROXY` / `HTTPS_PROXY` build arguments.

## Credentials

| Name | Needed for |
|---|---|
| `GHCR_TOKEN`, or `DOCKERHUB_USERNAME` + `DOCKERHUB_TOKEN` | pushing images (at least one registry) |
| `RELEASE_FORGEJO_TOKEN` | creating the Forgejo Release (falls back to the job token) |
| `RELEASE_GITHUB_TOKEN` | only when the GitHub side stays enabled |
| `ACTION_TOKEN` | read-only checkout of the private template repository |

## Release hooks

- The version is set in `VERSION` only. `scripts/sync-version.sh` copies it
  into `app/package.json` and the Helm chart; the root `dev` and `build`
  scripts run it first, and `vite-plugin-build-id` then writes
  `app/src/version.json` from the package version.
- `release/preflight.sh` refuses a tag whose version does not match the
  `VERSION` file (the only place the version is set), whose HEAD is not the
  tagged commit, or whose tree lacks the files the images and the assets are
  built from.
- `release/prepare.sh` builds the assets: `app-dist.tar.gz`,
  `nginx-ui-<NAME>.tar.gz` (plus `.digest`, Windows also `.zip`) for the
  targets of the upstream workflow, the standalone agent for `linux/amd64` and
  `linux/arm64`, `windows/amd64` and `windows/arm64`
  (`nginx-ui-agent-windows-<arch>.exe`), and `SHA256SUMS`. Linux targets are
  static musl builds cross-compiled with toolchains from musl.cc; Windows
  targets use Debian
  MinGW (arm64: llvm-mingw). A target whose toolchain cannot be fetched is
  skipped with a reason, and the hook fails only when no asset can be
  produced. `RELEASE_TARGETS` limits the target list and `MUSL_CC_BASE_URL`
  points at a mirror of the musl toolchains.

  Targets are built `RELEASE_BUILD_JOBS` at a time (default 2); each target
  logs to its own file under the build directory and the hook prints one
  status line per target plus the log tail of a failure. Package installs
  (MinGW, zip, xz-utils) are serialized.

  The hook uses the endpoints `Ensure release tools` exports: `APT_PROXY` for
  the packages it installs, `NPM_PROXY` (as `NPM_CONFIG_REGISTRY`) for npm and
  bun, and `GOPROXY` for the Go modules and, when the container has no
  suitable Go, for the Go toolchain itself (`golang.org/toolchain`; go.dev is
  the fallback when no module proxy is configured). The musl toolchains and
  llvm-mingw follow `HTTP_PROXY` / `HTTPS_PROXY`.
- Windows agent packages for the controller's agent upgrade release directory
  are built with
  `scripts/build-agent-release.sh <version> <arch> <channel> windows` (or
  `--os windows`), which produces `nginx-ui-agent-windows-<arch>.exe` and
  records `"os": "windows"` through `scripts/agent-manifest.py`. When merging
  by hand, pass `--os windows`; `--verify` checks the `os` of every entry.

## Known gaps

- Not built: `linux-loong64` (no public musl toolchain), `termux-arm64-v8a`
  (Android NDK), `macos-*` (macOS runner) and the OpenWrt package feed (SDK).
- No `.minisig` signatures: the hooks never see the signing key.
- The Alpine image has no nginx geoip module; the Debian image has it.
- The image build has no `.git` in its context, so the binary inside reports
  an empty commit hash.
- Only the compilation is cross-compiled. The runtime stage of a foreign
  platform (package install and s6-overlay download) runs under QEMU, which
  the Action registers on the runner.
