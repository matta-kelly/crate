# crate

crate makes a repo's **workspace**: the running system of one change, built from the repo's `crate.toml`. A person,
a test, an agent and the check all ask that one system whether the change works.

crate also keeps each repo's main on the server, through a **merge queue**. Main moves only to a tree that passed its
check, and only the queue moves it.

```
in a checkout                          on the server (a bare repo with crate's hooks)
─────────────                          ───────────────────────────────────────────────
crate up    ─► the workspace           crate land ─► the queue ─► the check ─► main moves
crate run   ─► a command in it                                                  │
crate down  ─► removes it                                  postsubmit, when the repo has one
                                                                                │ green
                                             the copy to GitHub, version tags, the publishes
                                             (app images, declared images, artifacts, npm)
```

| Part | What it is |
| --- | --- |
| [A workspace](#a-workspace) | The system of one change: its network, services, tools member and apps |
| [crate.toml](#cratetoml) | A repo's declaration: its image, services, tools, apps, dev image and the queue's keys |
| [The definition](#the-definition) | An app as every place runs it, in Kubernetes YAML |
| [The machine](#the-machine) | The limits crate puts on its own work, so it is safe on a machine no one tuned |
| [The dev image](#the-dev-image) | The image a workspace runs in: one per hash of its inputs, cached in the registry |
| [The merge queue](#the-merge-queue) | The only way main moves on the server. `crate land` is its client |
| [The ship](#the-ship), [Declared images](#declared-images), [Declared artifacts](#declared-artifacts), [The npm ship](#the-npm-ship) | What a green main publishes |
| [Events](#events) | Files that tell the next step on the server that something happened |
| [The record](#the-record) | One JSON line per step of each run, with its seconds |
| [Changing crate](#changing-crate) | crate's own check and release, outside the queue it ships |

## Commands

`crate [-C <checkout>] <verb>`. `-h` or `--help`, before or after a verb, prints the usage and exits 0.
`crate --version` prints the version and the commit. A usage error exits 2, and any other failure exits 1.

In a checkout:

| Command | Does |
| --- | --- |
| `up [--attempt] [-e NAME]...` | Makes the workspace what its folder asks for now |
| `run [--no-setup] [-e NAME]... [--] <argv...>` | Does what `up` does, then runs a command in the tools member |
| `url` | Prints the workspace's URLs, one per line |
| `logs [tools\|<app>\|<service>]` | Prints a member's output |
| `services` | Plays the services again |
| `down [<path>]` | Removes all of the workspace, its data too. The folder stays |
| `status [-all] [<path>]` | One table: each workspace, what it is now, and what the clean-up does with it next |
| `round [-act] [-at <time>] [<path>]` | The clean-up ([below](#the-clean-up)) |
| `land [--no-wait]` | Lands HEAD through the merge queue ([The merge queue](#the-merge-queue)) |
| `dev-image <hash\|ref> [--rev <commit>]` | Names the dev image ([The dev image](#the-dev-image)) |

- `up`
  - it changes only what differs from what the folder asks for, so a second `up` changes nothing
  - it never removes data. One that fails leaves what it made, for the next `up` to finish
  - `--attempt`: the workspace runs in a worktree of its own, with no route. It stays an attempt until its `down`
  - `-e NAME`: passes this shell's `NAME` to each dev server by name, as `run -e` does. It wins over the app's own
    values, those of `envFrom` too. The dev servers are made
    again to take it. The value lives as long as the workspace, as a podman secret (`<workspace>.passed`) until `down`,
    so a dev server that is made again later has it still. With that secret gone, `up` and `run` ask for each `-e` again
    before they change anything
  - each `up` is a run on the person's [record](#the-record)
- `run`
  - nothing is made or taken away while a command runs in the workspace. An `up`, a `run` or a `down` that must do that
    waits until the command ends
  - an app whose code was edited is only started again, and so is a service or an app that ended. That waits for no
    command, so one that runs beside it finds the app away for a moment
  - a setup that fails holds every command back. `--no-setup` is the way in to mend it: crate says that the environment
    does not match, leaves setup and the apps as they are, and runs the command
  - an app that is not healthy is said once, and does not hold the command back
  - the command runs in the caller's folder
  - its exit is the command's. Its stdin is the caller's (a pipe or a terminal). Its stdout and stderr stay apart. So
    a program can drive the tools member
  - `-e NAME` passes this shell's `NAME` by name, so a secret's value is never in argv
- `url`: with the machine's `[router] domain`, the HTTPS names the node's proxy serves. With none, the `.localhost`
  names
- `down`: a second `down` changes nothing. With a path, it ends the workspace of a folder that is no longer there, and it
  refuses while a folder is at that path
- `status` changes nothing. A `-` is nothing to say
  - `STATE`: `running`, `stopped`, or `in use` by a crate command, which it names below the table
  - `LEVEL`: whether the workspace is what its folder asks for now. If not, the next `up` or `run` makes it so
  - `LAST USED`: the last crate command in it, or the last edit of a file that git does not ignore
  - `NEXT`: what the clean-up does, and when, if nobody uses it until then
  - `sent from <folder>`: the commit that folder sent to the queue last, until a `land` said itself that it landed. In the
    queue and its place, checked now, landed, or refused and why, on one line with the log that holds all of it. On another
    machine than the server's there are no logs, so it says no place and no reason
  - what crate cannot tell is `not known`, and why is below the table. So are the things that no workspace owns: crate
    never touches them. `-all` names each one
- a verb that waits for another crate command in the same workspace, or for an attempt's turn, says so at once, and for what

On the server, as the account that holds the bare repos. These verbs also send their record to the system journal
([The record](#the-record)):

| Command | Does |
| --- | --- |
| `init <bare> [<github url>]` | Puts crate's hooks and rules on a bare repo |
| `apply <file\|->` | Makes the server match its declaration |
| `queue <bare> [jump <sha> \| run]` | Shows the queue, puts a change first, or runs the repo's worker |
| `hook <pre-receive\|post-receive>` | One of the git hooks. The scripts in `hooks/` run it |
| `postsubmit <bare>` | Runs postsubmit on main as it stands |
| `ship`, `images`, `artifacts`, `npm`, `cache` (each `<bare>`) | The publishes and the dev image cache. Each green main starts them, each in a process of its own |
| `github-login <get\|store\|erase>` | The git credential helper for github.com ([The merge queue](#the-merge-queue)) |

## A workspace

`<workspace>` below is the workspace's name: `<name>-<folder>`, from crate.toml's `name` and the checkout's folder.
What a name cannot hold is a `-` in it: a folder `tofu-1.13.12` gives `<name>-tofu-1-13-12`. It is `<name>` alone when the folder is the name. A workspace keeps its name until its `down`, though crate.toml's changes.

A workspace belongs to its folder's real, absolute path, and each thing it makes has that path as its label
(`crate.folder`). So:

- a copy of a folder is another workspace
- a folder that moves starts with new data. The old data waits at the old path: move the folder back to find it, or end it
  at once with `crate down <old path>`
- a folder made again at a path finds what is there, made to match what it asks for. `crate down` gives it a clean start
- when another workspace has the name, or things with no such label have it, `up`, `run` and `down` say `conflict` with what
  has it, and change nothing

### The clean-up

`crate round` is the clean-up. It stops a workspace that nobody used or edited for a day, and its data stays. It removes one
whose folder is gone for a week, by a look each day, and each [dev image](#the-ledger) that nobody used for a week. When the folder above it is not there either (a disk that is not
mounted), or cannot be read, it does nothing. `crate round -at <time>` only says what it would do then.

It acts only with `-act`. Without that it says what it would do, and does nothing. `crate status` says when no round acted
in the last two hours.
`units/` holds its timer and its service, `crate-round@<account>`, for the account that has the workspaces. They run it each
hour. crate installs neither: the node's own configuration does, and switches the timer on.

What a workspace is made of:

```
<workspace>
├── network      its own (isolate=strict). An attempt's network has no route outside
├── services     one pod each, reached by its name (postgres)
├── tools        the tools member: the dev image and the checkout. Commands run here
└── apps         each [[apps]] is a Pod of its own, <workspace>-<app>, reached by its name (web)
    └── routes   one per port of each app
```

The routes:

| Route | With no domain | With the machine's `[router] domain` |
| --- | --- | --- |
| the workspace's own host: the first app's first port | `<workspace>.localhost:8080` | `https://<workspace>.<domain>` |
| each port | `<port name>.<workspace>.localhost:8080` | `https://<port name>--<workspace>.<domain>` |

A check and an attempt have no routes and no router.

### How the apps run

| Kind | What runs for each app |
| --- | --- |
| a person's workspace, an attempt | The app's `command`, its dev server, in the dev image with the checkout. An app with no `command` does not run |
| a check, a postsubmit | Each app, as a workspace has it: the image that ships, run as its definition says production runs it |

- a check builds each app whose inputs the change touched. Any other runs from the image that a check before it
  [kept](#the-ship) for the same inputs, or is built too when that is not there
- postsubmit's "touched" is since the last green main, or every app when no main is green
- the builds go one after the other, and then the apps start side by side, in a workspace too. One that fails stops no
  other, and each that failed is said
- a check does not build or play an app of the workspace alone: one with no `build`, no `publish` and no
  `Containerfile` in its folder
- each app is its [definition](#the-definition), played by `podman kube play` as one Pod
- each app waits until its health passes, for at most a minute. An app that stops, or is not healthy in time, fails
  `up` with its last output
- an app that `crate.toml` no longer names goes at the next `up` or `run`, with its routes and its secrets

### How a member reaches an app

- the tools member reaches each app by its name. It also has `CRATE_APP_URL_<APP>`: the app's name in upper case,
  each `-` a `_`, with the value `http://<workspace>-<app>:<first port>`
- a browser test opens that URL, not the bare name: Chrome sends a bare top-level name (`web`) to https
- another workspace's app: a person's workspace with routes has `CRATE_ROUTER` in the tools member and in each dev
  server. It is the router's URL on the workspace's network (`http://workspace-router`). A request there with the
  other workspace's host (the host of the first line of its `crate url`) reaches that app
- each workspace's own network keeps everything else apart

### The tools member

- its volumes: each folder of `[tools] volumes` is a volume named `<workspace>-<folder>`, with the folder's leading
  dots taken away and each other character that is not `a-z` or `0-9` made `-`
- an `up` or a `run` keeps the tools member when it would make it the same way. It makes it again when not (a new dev
  image, a mount, an env), as it does each service and app. The `crate.key` label holds the hash of how it was made. The
  volumes are kept, and setup runs once more
- a linked worktree's workspace also mounts its main clone's git folder, read-only at the same path, because the
  worktree's `.git` points into it. The queue's check mounts the bare repo the same way. So git reads work in the
  workspace. A commit is made outside it

### The confinement

These run as container root with no user namespace: the tools member, the setup's prime, the smoke of a dev image, an
image's `test`, the dev server and the workspace router. Their uid 0 is the account's own uid. So their files are the
account's, and a plain `rm` deletes them. crate takes from them what they do not need:

- every capability is dropped but three:
  - `DAC_OVERRIDE` and `FOWNER`: root writes and chmods in the image's `node`-owned home, cache and tool folders
  - `SETFCAP`: for `unshare -r`, which maps uid 0 in a new user namespace
  - the router keeps `NET_BIND_SERVICE` alone, which Caddy's binary carries as a file capability
- `no-new-privileges`: a setuid or file-capability binary gains nothing when it runs
- at most 2048 tasks, and the memory of crate.slice's line ([The machine](#the-machine)), with no swap beyond it
  - on the tools member, the prime, the smoke, the test and the router, these are podman's own limits
  - the dev server, and the services and apps a definition plays, are in a scope crate makes, with no podman cgroup,
    so they stay in crate's slice. podman then applies none of a container's limits to them: not the definition's
    `resources`, and not a pids limit (tried: `memory.max` stays `max`). So crate puts the same two limits on that
    scope (systemd's `TasksMax` and `MemoryMax`), for the pod's containers together
  - on a remote engine there is no scope, so there is no limit

What this breaks, for a repo's own scripts in the tools member and the dev server:

| Breaks | Why |
| --- | --- |
| `sudo`, `su`, `gosu` to another user | no `SETUID`, `SETGID`, and no privilege to gain |
| `chown` or `chgrp` to a uid other than the account's | no `CHOWN` |
| `tar -x` as root, which restores the archive's owners | it calls `chown`. Use `--no-same-owner` |
| a binary that needs a file capability or the setuid bit (`ping`, `newuidmap`) | no new privileges |
| a bind to a port below 1024, where the kernel's `ip_unprivileged_port_start` does not allow it | no `NET_BIND_SERVICE` |
| a signal to a process of another uid | no `KILL` |
| a chroot | no `SYS_CHROOT` |
| `mknod` | no `MKNOD` |

The checks of the 14 repos of crate's own runs pass without any of these.

`crate up` refuses the dev server's Pod, and says why, when its definition sets any of these:

- `hostNetwork`, `hostPID`, `hostIPC`, `shareProcessNamespace` or `hostUsers`
- the Pod's own `securityContext`
- a `hostPath` volume (crate adds its own: the checkout and the mounts)
- a `hostPort`
- any annotation but `io.containers.sdnotify`. This is an allow-list, so a podman or Kubernetes seccomp annotation is
  refused with the rest
- an `imagePullSecrets`
- a `resources` key other than `cpu` and `memory`. podman 5.4.2's kube play reads the keys of `resources.limits` as
  device names, and sets up the CDI device each one names (tried: one it cannot resolve fails the start)

The 14 repos' definitions set none of these, and three have `io.containers.sdnotify`. A check and a postsubmit play
the definition production runs, so crate does not refuse it there.

crate does not rename a definition's volumes and secrets. In a workspace, a `persistentVolumeClaim` and a secret are
still the account's own volume and secret, as in production. All the workspaces of the repo share them, and so does
the node's own app if it runs on the same account. Examples: board's `board-data`, loke's `loke-data`,
sysmantic-shop-tools' `sst-state`, and hearsay-bay's `hearsay-bay` secret. Private volumes for a workspace are a
change of their own.

## crate.toml

```toml
crate = "5"                     # the version of crate.toml this crate reads
name = "publicpersona"          # the repo's name: its workspace's and its dev image's
services = ".crate/pod.yaml"    # the services file, or no services

[tools]
setup = "pnpm install --frozen-lockfile"   # run when the tools member is made or a lockfile changes; a check's, once per key
volumes = ["node_modules", ".next"]        # checkout folders kept in volumes; ["node_modules"] when absent
env = { POSTGRES_HOST = "postgres" }
fetch = "checks/pins"                      # prints what the check reads from a private registry: source and digest

[[apps]]                                   # one per app: the first app's first port is the workspace's own host
name = "publicpersona"                     # its Pod, its alias, its image and its pin line: unique across the fleet
folder = "deploy"                          # its definition: app.yaml, dev.yaml, and prod.yaml when it ships
build = "Dockerfile"                       # the image a check runs and that ships; <folder>/Containerfile when absent
command = "pnpm dev"                       # the dev server in a workspace; none: it does not run there
reload = true                              # the dev server takes edits by itself; else crate starts it again after one
publish = "ghcr.io/matta-kelly/publicpersona"   # where it ships, no tag; none: it never ships
inputs = ["src", "package.json", "pnpm-lock.yaml"]   # the shared paths it reads

[dev]                                      # the dev image: the paths its hash covers
inputs = [".crate/Containerfile", "pnpm-lock.yaml", "package.json"]

[[changes]]                                # a kind of change that needs less than everything; any other runs everything
name = "notes"
files = ["README.md", "_well/**/*.md", "publicpersona.md"]   # each note by name: any other Markdown is code
checks = []                                # what scripts/check.sh runs for it: nothing, so there is no check at all
```

A key crate does not know is an error that names it.

`setup` must fail when it could not do all its work. The queue runs it once with no service there and a read-only checkout,
and each check starts from the volumes it filled. A setup that needs more, as one that migrates a database, fails then, so
crate runs it in each check. One that hides its failure (`|| true`) seems to have passed: the check then meets a database
with no tables.

### The keys

| Key | When absent | What it is |
| --- | --- | --- |
| `crate` | refused | `"5"`. Any other value is refused |
| `name` | refused | The repo's name: its workspace's and its dev image's |
| `services` | no services | The services file |
| `image` | the change fails (`crate.toml names no image`) | The image the check's tools member runs: `"dev"`, the repo's dev image, or an image ref |
| `timeout` | 900 | The check's limit, in seconds |
| `batch` | 4 | The most changes one run of the queue checks |
| `ship` | no versions | How a version ships: `npm` or `source` ([The merge queue](#the-merge-queue)) |
| `packages` | `"."` | The package folders that get versions, separated by spaces |
| `postsubmit` | no postsubmit | The command of the slow sets, run after main moves |
| `postsubmit_timeout` | 3600 | postsubmit's limit, in seconds |
| `[tools] setup` | no setup | Runs when the tools member is made, and when a `[dev] inputs` file (a lockfile) changes |
| `[tools] volumes` | `["node_modules"]` | The checkout's folders kept in volumes |
| `[tools] env` | none | The tools member's environment |
| `[tools] fetch` | none | Prints what the check reads from a private registry (below) |
| `[dev] inputs` | refused | The paths the dev image's hash covers. They must hold its Containerfile |
| `[dev] image` | `ghcr.io/matta-kelly/<name>-dev` | The dev image's repository, with no tag |
| `[dev] containerfile` | `.crate/Containerfile` | The dev image's recipe |
| `[[apps]]` | no apps | The repo's apps (below) |
| `[[images]]` | none | Images the repo publishes for a node or another repo to pin ([Declared images](#declared-images)) |
| `[[artifacts]]` | none | Programs the repo publishes at each version, for a node to pin ([Declared artifacts](#declared-artifacts)) |
| `[[changes]]` | every change runs everything | The kinds of change that need less than everything ([below](#changes)) |

Version 5 refuses the keys of older versions, each with what takes its place: `[app]`, `ship = "image"`, and an
app's `env`, `health`, `ports`, `needs`, `quadlets` or `deploy`. `ship` names only how a version ships. An app with
`publish` ships whatever `ship` says ([The ship](#the-ship)).

### services

- the file holds Pod documents, each named `WORKSPACE-<service>`
- `WORKSPACE` becomes the workspace's name, and each pod joins the network as `<service>`
- no `resources` limits
- a volume is `<name>-<key>`
- a service that has ended is said at once with its last output, and nothing waits for it
- setup, the apps and the command come once each service listens on its ports, so none of them has to ask twice
  - they are the `containerPort`s of a container, or, when it names none, what its image exposes (postgres: 5432)
  - crate waits a minute at most. Then it says which port nothing listens on, once, and goes on
  - it does not wait for a service with neither, and says so

### fetch

`fetch` is a command that prints what the check reads from a private registry, one line each: its source and its
digest (`sha256:<hex>`). It runs in the tools member, from the checkout, with no login.

- a source is an OCI repository, fetched by the digest with all it refers to, or an https URL, a file
- before the check, and before each `crate run`, crate fetches each line into an OCI image layout. Each blob is proved
  by its digest
- crate uses the account's own registry login, where podman keeps it: `REGISTRY_AUTH_FILE`, else
  `$XDG_RUNTIME_DIR/containers/auth.json`, else `~/.config/containers/auth.json`
- the tools member reads the layout read-only at `/run/crate/fetched`, which `CRATE_FETCHED` names. It never sees the
  login, so code in a change never holds a credential

### [[apps]]

Each app is its own Pod, built, played and shipped on its own.

- `name`: `a-z`, `0-9` and `-`, not first or last a `-`. Unique among the repo's apps, and across the fleet. When the
  app ships, the last part of `publish` must be its name
- `folder`: needed. It holds the [definition](#the-definition)
- `publish`: a repository with no tag. crate tags each build
- the inputs: always the folder, `build` and `crate.toml`, plus the shared paths `inputs` names
  - a change to one of them checks the app
  - in a workspace, an edit of one of them, saved or a new file that git does not ignore, starts the dev server again at
    the next `up` or `run`, since a server may read its code once, at its start. So what an app writes beside its code
    belongs in `.gitignore`
  - with `reload = true` the dev server takes edits by itself (`next dev`, `node --watch`, `uvicorn --reload`), and
    crate leaves it alone when they change. That is the faster one
  - the app's image tag is the build number of the last main that changed one ([The ship](#the-ship))
  - a one-app repo with `inputs = ["."]` is checked and tagged by each main
- the ports: each app's are its own. Their names are unique across the repo's apps, as each is a route's label
  (`<port>--<workspace>`)
- a built app needs at least one port
- the dev image needs the tool a livenessProbe calls (`wget`) when the dev server runs it

### [[changes]]

The one place where a repo says which of its checks a kind of change needs. A repo with no `[[changes]]` runs everything
for each change.

- `name`: what the log and the record call the kind
- `files`: patterns of paths from the root. `*` stays in a folder, `**` crosses folders, `?` is one character
  - a kind that needs no checks names its folders and files, and any file it does not name is code, because crate cannot see
    that a test reads a `.md`: so a forgotten file runs more, never less. crate refuses `checks = []` with a pattern that
    starts with a wildcard (`**/*.md`), and no pattern leaves files out
- `checks`: the arguments `scripts/check.sh` runs with, as `postsubmit` names its sets. `[]` says that no check reads such a
  file. The key is needed, so "nothing" is always said
  - a run whose files are of several kinds gets the checks of all of them, in one call. So check.sh must take several
- the queue reads the files from each commit that the run puts on main: one that is deleted counts, and one that is renamed
  counts at both of its paths. For a batch, that is the files of all its changes together
- when each file needs nothing, there is no check: no dev image, no setup, no build, no app and no slot. The change lands,
  and what follows a land goes on. On a green main, postsubmit does not run either
- when there are named checks, the rest of the check stays as it is: the apps and images whose inputs changed are built, the
  apps run, and `scripts/check.sh` gets the names

Everything runs, whatever `[[changes]]` says, when:

- a file is of no kind, or is a link, a program (its executable bit) or a submodule
- a file is what every check stands on: `crate.toml`, `scripts/check.sh`, `services`, the `[dev]` inputs and Containerfile,
  or a file in `.github/workflows`
- a kind says that its file needs nothing, and the file is an input of an app or of a declared image. What ships is what was
  tested, so a README that a build reads is code with no word of the repo. An app with `inputs = ["."]` has every file
- no check would run, and the land may make a version (`ship`)
- git does not say what changed, or no file did

The log says which of these it was. If a repo names a file that a test does read, a break
in it lands, and the next change that runs everything fails on it.

## The definition

An app's `folder` is the app as a workspace, a check and production each run it. It is Kubernetes YAML, the format
podman plays by hand (`podman kube play`) and under systemd (a `.kube` Quadlet).

```
<folder>/
├── app.yaml       the app: one Pod, its containers and init containers, their images (<publish>:VERSION), ports,
│                  livenessProbe and securityContext, and each value (configMapKeyRef) and secret (secretKeyRef, or a
│                  secret volume's secretName) by name
├── dev.yaml       a workspace's and a check's values (a ConfigMap) and secrets (a Secret), each named as app.yaml
│                  names them
├── prod.yaml      when it ships: production's values, a ConfigMap. Its secrets are the node's own podman secret of
│                  the same name
├── <name>.kube    optional, when it ships: the app's unit settings (UserNS, registry login, start on boot)
└── Containerfile  its build, unless build names another
```

- the play: crate joins app.yaml and dev.yaml into one file of its own, and plays it on the workspace's network as
  `<app>` and `<workspace>-<app>`
  - each name podman keeps is the workspace's and the app's: the Pod is `<workspace>-<app>`, and each Secret is
    `<workspace>.<app>.<its name>` (also a secret volume's, which podman makes as a volume of that name)
  - so two workspaces never meet, and two apps' secrets of one name never meet
- the binding: each key app.yaml names, a deploy must give. podman refuses a play that lacks one, and names it
- a check and a postsubmit: the app's `build`, the image that ships, takes the place of each image that ends in
  `:VERSION`. It runs as the definition says production runs it
- a person's workspace and an attempt: every container runs in the dev image, with the checkout as its working folder
  and its volumes mounted
  - as container root (the account's own uid on the host, no user namespace), with a securityContext that drops every
    capability but the tools member's and allows no privilege escalation ([The confinement](#the-confinement))
  - the app's container, the first, runs the app's `command`. It takes `up -e` (its value is written to the play's
    file, never to argv) and `CRATE_ROUTER`
  - an init container runs its own command from the checkout, so a relative command (`db/migrate.sh`) runs the
    change's file. It runs at each start of the app, so after each edit of the app's code too
- the health: the app's container's livenessProbe ([How the apps run](#how-the-apps-run))
- the ports: the app's container's named ports. They make the routes and `CRATE_APP_URL_<APP>`, and are the port a
  built app must have
- the ship: app.yaml as `<app>.yaml` and prod.yaml as `<app>.prod.yaml`, each `image:` that ends in `:VERSION`
  stamped, and `<app>.kube`, the Quadlet that plays them (`Yaml=`, `ConfigMap=`)
  - so each app's files sit beside every other app's in a node's Quadlet folder ([The ship](#the-ship))
  - an app's own `<app>.kube` ships as it is, if its `[Kube]` names exactly those two files
  - the node's drop-in, `<app>.kube.d/<app>.conf`, adds the node's own lines: network, port, order
- a definition that is not one Pod with a container, or values that are not ConfigMaps and Secrets, fail `up` and say
  why

## The machine

crate bounds its own work on every machine it runs on, with no tuning: one line under all of it, an order between its
kinds, and a count of each. Root's settings (dazoo on the server, deeotee on the laptop) are a backstop for the work
crate does not run.

- the line: crate's own slice, `CRATE_SLICE` (`crate`) under the user's manager
  - it gets a `MemoryHigh`: a quarter of the machine's memory, or the machine file's `[slice] memory`
  - it gets a `CPUWeight` and an `IOWeight` of 50, below a sibling's 100
  - past the line, the kernel reclaims and slows crate's own work, and kills nothing. So crate's memory and its page
    cache never press on the desktop or a node's other services
  - the line also holds crate's unwritten data to a share of it (about 0.6, measured)
  - the properties are `--runtime`, set again by each process's first placement
- the controllers: the line needs cpu, io and memory delegated to the user's manager. A slice that lacks one fails the
  placement, and the error names root's fix. So crate never runs unbounded without saying so
- the order: each kind gets a slice under crate's own, with a `CPUWeight`: a person's work first, then a check, then
  postsubmit and attempts
- the scope: every podman call that writes the store, or starts what does (a pull, a build, a container's run or
  create, a kube play), runs as `systemd-run --user --scope` in the workspace's slice
  - so podman's own work (a layer's unpack and commit) is the slice's, not the caller's
  - the containers it starts get the slice as their `--cgroup-parent`
- the count: `[count]` says how many checks, postsubmits and attempts run at once. Past it, one waits its turn, for at
  most an hour. A slot is a file, `$XDG_STATE_HOME/crate/slots/<kind>-<n>`, locked by who is in it, so one that dies
  frees it. An attempt keeps its slot until its `down`
- crate's own lasting processes (a queue worker, a postsubmit, a publish, the dev image cache) are detached from the
  push or the unit that starts them. Each runs as a service of the user's manager in crate's slice, so the end of a
  oneshot unit (a timer's `crate apply`) does not stop it. The start waits until it runs. A manager that does not
  answer, or a service that does not start, fails it, and the error says so
- a remote engine (`CONTAINER_HOST`): its work runs on the engine's machine, so crate places nothing, holds nothing,
  and says so once

The machine file is `/etc/crate/machine.toml` (`CRATE_MACHINE` names another). It holds crate's keys alone, and a key
crate does not know is an error. No file means the defaults.

| Key | Default | What it is |
| --- | --- | --- |
| `[count] check`, `postsubmit`, `attempt` | 1 each | How many of each kind run at once |
| `[slice] memory` | `"25%"` | crate's memory line: a share (`"25%"`) or a size (`"8G"`) |
| `[router] address` | `127.0.0.1` | The IP the workspace router listens on, such as the node's mesh address, so the node's proxy reaches it |
| `[router] domain` | none | The name the node's proxy serves the router at, over HTTPS, under one wildcard name `*.<domain>` |

With a domain, each workspace answers at `<workspace>.<domain>`, and each route at `<route>--<workspace>.<domain>`.
Each is one label, so the wildcard covers them.

## The dev image

A repo has one dev image per hash of its `[dev] inputs`. It lives in ghcr as
`ghcr.io/matta-kelly/<name>-dev` (or `[dev] image`). A repo declares `name` and `[dev] inputs`. crate guesses neither,
and refuses a `crate.toml` that lacks one, in the queue too.

`up`, `run` and the queue's runs put `<image>:<hash>` in the machine's store: its copy, else a pull, else a build with
no push. `crate dev-image <hash|ref> [--rev <commit>]` names it:

| Mode | Does |
| --- | --- |
| `hash` | Prints the hash of the inputs at the commit |
| `ref` | Prints `<image>@<digest>` of `<image>:<hash>`, else of `<image>:main`. Never builds |

It is of the commit. An edit of its inputs that is not committed is not in it, and each `up` and `run` says so.

The smoke: a build is kept only when `[tools] setup` passes in it with no network, on a copy of the commit's tree. So
the image holds what the lockfiles name, and a workspace's setup downloads nothing. A repo with no setup has no smoke.

### The cache

The registry holds each dev image by the hash of its inputs, so its copy is the same image on every machine.

```
the cache
├── the writer: the merge queue on the server, alone
│   ├── a check or a postsubmit that makes a dev image starts `crate cache <bare>`. It pushes the image by its hash at
│   │   once, in a process of its own, so an upload never holds a check. An image whose change never lands is pushed
│   │   too: it is addressed by hash, so it misleads no one
│   └── a green main pushes its own image again as <image>:main, the image `ref` falls back to
├── the readers: every other machine. It pulls by the hash, and builds only an image no check has made yet:
│   the change that edits an input, in its author's workspace
└── a push that fails (no login, a registry that is down) is recorded. The next check, the next green main, the
    worker's next start and `crate apply` try it again
```

- the writes need podman alone, logged in by the ship's login ([The ship](#the-ship))
- the cache's state is in `<bare>/crate/cache`: `pushed` (each hash pushed), `main` (the hash `:main` is) and
  `run.log`

### The ledger

The ledger is crate's own list of the dev images it made or pulled on a machine. It is never a copy of the store.

- each dev image crate puts in the store is one line of `$XDG_STATE_HOME/crate/dev-images` (`<image>:<hash>`)
- each read asks the store about an entry, and drops the entry when the store lost it. A tag the store lost leaves the
  ledger when the cache next asks for it
- a missing file is an empty ledger. A corrupt one is made again empty, with a `held` error line on the person's
  record. It never needs a fix by hand, and no verdict depends on it: a check looks its image up by name, and pulls or
  builds it by hash
- the cache pushes what the ledger holds and the store has
- an image that nobody used for a week goes, by `crate round` and by `crate apply`. The one its repo used last stays, and
  so does one that a container uses. A new image removes no other: another workspace may be about to run in it
- two that need one image at once make it once, and the second waits
- an image of a version before the ledger is not in it. The nightly prune takes it

### A busy store

crate asks the store about a tag by name (`podman image exists`), and never lists it. A listing (`podman images`)
reads every image of the store with its size, so it waits for any write to the store (a prune, an `image rm`, a
build's commit). On a machine that runs many builds, a call of crate that only wanted a name waited with it, past its
limit (`podman images did not finish within 30s`).

A lookup by name waits too, so every lookup of the store (`image exists`, `network exists`, `inspect`, `tag`,
`image rm`) has one rule:

- an ask that passes `limit.Podman` (30 s) is "not known yet". It is never a failure, and never a "no"
- a caller has one budget for a busy store, `limit.Busy` (15 min), for all its asks together. It spends only the time
  of asks that got no answer. It asks again until the budget is spent, and stops at the end of its context. So a busy
  store fails no caller, and holds none longer than its budget
- who takes a budget:
  - the queue's check, at its top. Its image, its up, its down and the builds of its images and artifacts after it
    all wait within it
  - a postsubmit, for its run
  - the cache, the ship and the images publish, each for a run
- a "not known yet" is an error of the machine, never a verdict on the change
- at the end of its `timeout`, a check failed only if its own time reached the limit. Its own time is the time it ran,
  less the time its asks waited for a store that did not answer
  - a check that waited most of its time for the store, and was then stopped, is an error
  - a check that ran its whole time is a fail, whatever the store did
- whether the engine is remote is asked at the start of an up, within that budget, and never while another caller
  waits for the answer
- the starts of the side jobs (the cache, the publish) and every clean-up (the older dev images, the ship's kept
  images) ask once. On a "not known yet" they start or remove nothing, and record nothing. The next start asks again
- the slot of an attempt whose network is not known yet stays held
- the probe of a paused machine ([Whose fault](#whose-fault)) counts a busy store as an answer for its `image exists`
  only: a busy store is a working one. Its `podman info`, and its network made and removed, are errors when they pass
  the limit. So a machine whose podman does not answer them stays paused, and `crate apply` probes it again
- a real failure of an ask is an error, as before

## The merge queue

A repo's main lives in a bare repo on the server, and moves only to a tree that passed its check. Only the queue moves
it: a change enters the queue, the queue checks it on top of the changes ahead of it, and lands it when it passes.

### Landing a change

`crate land [--no-wait]` runs in a checkout whose remote `server` is the bare repo. HEAD enters the queue, and the push
prints the check's output and the verdict.

- landed: it exits 0, and the repo's main checkout fast-forwards
  - a linked worktree that landed is removed, with its workspace and its branch
  - it is kept, and crate says for what, when it holds more than what landed, by a look after the verdict: a later commit,
    an edit, a file that no rule of the commit ignores, an ignored file with `.env` in its path, or a repo
  - it is kept too when its workspace's name is on things with no folder's label, as an older crate made them: once the
    folder is gone, nothing would end those. crate names them
  - "removed" is said once crate looked for all of it and found nothing. If not, it says what is left
  - the commits that only the worktree's log held (an amend and a rebase leave some) stay in the repo for 30 days, as
    `refs/crate/left/<day>/<commit>`. `git log <commit>` shows one
  - the main clone is never removed. In it, and in a worktree that is kept, the branch moves to main, unless it has a later
    commit, or main has a file where an edit or an ignored file is. git names that file, and nothing moves
  - a `land` that was cut off, or that runs beside another, takes the same verdict: when the server says that the commit
    landed and main still holds it, the next `land` only ends the folder. A commit that landed and was reverted goes in again
  - a copy of a worktree cannot land: its git directory is the first one's
- not landed: it exits 1
- `--no-wait` returns once HEAD is queued. `crate status` says what became of it
- a change already in the queue is waited for

### How the queue works

```
the merge queue: main moves only to a tree that passed, and only the queue moves it
├── the door (pre-receive): what a push may do
│   ├── refs/queue/<sha>: the change enters the queue. <sha> is its commit, which shares history with main
│   ├── :refs/queue/<sha>: it leaves the queue
│   └── main is never pushed, nor refs/landed. A version tag is refused. Other branches are free, and kept
├── the queue: its changes in order, each held by its ref until its verdict
├── the worker: one per repo, while changes wait
│   ├── runs side by side, as many as the machine's [count] check, each in its own slot: a worktree (runs/<n>) and a
│   │   workspace (crate-<repo>-check-<n>) whose tools volumes hold its setup
│   ├── a run checks up to `batch` waiting changes (4 by default), on the tip of the run ahead. So each run checks
│   │   what main will be. A change on that tip moves it there. Any other has its commits rebased onto it, with its
│   │   author kept and crate as the committer
│   ├── a conflict: decided on main alone, as a merge queue reports one only on the branch's own tip
│   │   ├── a change that does not apply on main leaves, with the files it conflicts on
│   │   └── a change that does not apply on a change ahead of it (in its batch, or in a run ahead) waits for that
│   │       change to land or leave. No run starts behind it until then. Its log says so
│   ├── the head run passes: main moves to its tip by compare-and-swap, and its changes land. Then postsubmit, when
│   │   the repo has one. Once main is green: the copy to GitHub and the release
│   ├── a run fails: the runs behind it start again without it. Its failure counts once every run ahead has passed.
│   │   Then a change checked alone leaves, and a batch is checked again in halves until the culprit is alone
│   └── a run errs: crate could not check it, so it decides nothing. Its changes stay at the front, unsplit, and are
│       checked again (Whose fault, below)
└── the verdict: the push waits, and prints its change's output until its last line:
    `crate: landed <sha> as <main>` or `crate: not landed: <why>`. `git push -o crate.wait=no` returns once queued.
    A change that lands is kept as refs/landed/<sha>, at the main commit it landed as: the verdict a client reads
```

- the check: `scripts/check.sh` in a workspace of kind check (its services, its tools member on the repo's `image`,
  its built apps), with `CHECK_BASE` the run's base, within `timeout` seconds (900 by default)
  - the files a run changes may need less: only some checks, or none at all ([[[changes]]](#changes))
- the workflows rule: crate is the only build and check of a repo it serves, so GitHub never holds a second check that
  can disagree with the gate
  - a run whose changes add or change a GitHub Actions workflow (`.github/workflows/*.yml` or `*.yaml`) that does more
    than publish what crate made is refused, before its check, as the change's fault
  - the one shape allowed is publish-only ([The npm ship](#the-npm-ship))
  - a workflow the changes delete, or leave as it is, is not read
- a check's setup runs once per key: the image (a dev image's tag is the hash of `[dev] inputs`), `[tools] setup`,
  `volumes` and `env`
  - the slot's kept volumes are its bases. Setup fills them once, from a read-only checkout, before the services start
  - each check mounts them as overlays (podman's `:O`). It reads what setup made, and what it writes is gone with it.
    So every check starts as if setup had just run
  - a setup that writes outside its volumes (a `prepare` that builds into the checkout), or needs a service, cannot fill a
    base. Its key runs setup in each check's tools member, as a workspace does
  - the same holds for postsubmit
- a check and postsubmit are workspaces of the queue's own checkouts, made and ended as every other one. All but the bases
  goes at the end. What a check that was killed left goes when its slot is next taken, or by `crate round`
- `crate queue <bare>`: the queue, each change's place, and what it is doing
- `crate queue <bare> jump <sha>`: the change goes first, checked alone, and every run starts again behind it
- `crate queue <bare> run`: runs the repo's worker
- a worker that stopped starts again with the next push, the next wait, or `crate apply`
- a worker follows the current release. crate's install is a folder for each version beside a link named `current`
  (`/usr/local/lib/crate/<version>`, `/usr/local/lib/crate/current`)
  - the worker looks at that link while it works. Once it names another version, the worker takes no more runs, ends
    those it has, and replaces itself with the current release's binary (the same process and unit, the same
    arguments)
  - so a queue that is never empty still moves to a new release after one change's runs, and the changes that waited
    are checked by the new binary
  - a worker whose install has no such link goes on as it is

### Whose fault

A run ends in pass, fail or error (`internal/fault`).

| Verdict | Means | Examples |
| --- | --- | --- |
| fail | The change is wrong | its crate.toml or services file, its dev image's build or smoke, its setup, an app's build or health, its check.sh's exit, its check past `timeout`, a conflict |
| error | crate's machine failed, so crate could not check it | podman, a pull, the network, a slot, a tree, the cache |

- how crate decides: `record.VerdictOf(err)`, for each step and each run, in every layer
  - an error is a fail only when it is marked as the change's own (`fault.Change`, `fault.Own`)
  - any other is an error. So a podman or git call that times out or fails, a registry that does not answer, the
    cache, a slot and the machine are errors by default. A new failure of crate's own can never read as a verdict on a
    change, and a failure nobody marked is never blamed on a change
  - the failed step is the line's `failed_check`, and its reason names the machinery
    (`podman info did not finish within 30s`)
  - a check script that exits non-zero, a check past its `timeout`, and a land that does not apply stay fails
- what `crate land` says
  - an error: `crate land: <sha> was not checked: crate could not check it, and the change is not at fault ... Land it
    again`
  - a fail: `did not land ... Fix it, commit, and land again`
- an error rejects nothing and splits nothing. The run's changes stay at the front and are checked again, and each
  change's log says why it waits
- a change with 3 errors of its own, on a machine that is not paused, leaves with
  `crate: not landed: error: crate could not check it 3 times (<why>); land it again`
- the pause: the machine counts errors in a row, for all its repos (`$XDG_STATE_HOME/crate/health.json`)
  - the 3rd pauses it: no run starts, the workers stop, and `crate land` and `crate queue` say why
  - a pass sets the count back
  - each `crate apply` probes a paused machine: `podman info`, `podman image exists` of a name that is not there, and
    a network made and removed. When the probe passes, the machine is well again and the workers start
- a postsubmit that errs neither reverts nor goes green. `crate apply` runs it again, up to 3 times

### Postsubmit, green and the release

- postsubmit: the slow sets, in a workspace of kind postsubmit, after main moves, one run at a time. Red puts a revert
  to the last green main first in the queue
- green: a main that passed every set it has, the gate's and postsubmit's. A repo with no postsubmit is green as it
  lands
- only a green main is copied to GitHub and released. So GitHub, and whatever builds or deploys from it, never sees a
  main that postsubmit failed. A red main stays on the server until its revert lands, and the copy after that carries
  both
- the release: each green main tags a version of each of `packages` whose files changed since its last version and
  whose commits ask for one
  - Conventional Commits as semver. Before 1.0.0, each bump moves down a place
  - the tag is `v<version>` for the package `.`, and `<folder>-v<version>` for any other
  - the tag is the truth. `ship` names how it publishes: `npm`, the tarball its check packed, from the tag's GitHub
    release ([The npm ship](#the-npm-ship)); `source`, the tag alone
  - crate copies each tag to GitHub alone, because GitHub starts nothing for a push of more than three tags
  - a package's first version is tagged by hand in the bare repo: `git -C <bare> tag v<version> <commit>`
  - an app's image has no version: crate ships it itself, by a build number, whatever `ship` says
    ([The ship](#the-ship))

### The server

- `crate init <bare> [<github url>]`: puts the hooks on a bare repo. They are the install's, by the path crate was run
  by. So through a link to the install (`/usr/local/lib/crate/current`), the hooks follow it to each new version
- `crate apply <file|->`: makes a server match its declaration. The keys: `GIT_HOME` and `GITHUB_BASE` (both needed),
  `REPOS` and `INTAKE`. A new repo's main is seeded from GitHub's. crate's own version is its install's
- `hooks/` holds two one-line scripts that run `crate hook <name>` from the install beside them
- the queue's state is beside each bare repo, in `<bare>/crate`: `queue.json`, each change's log and its last status
  posted (in `queue/`), the runs' worktrees, the worker's log, postsubmit's, the ship's, and the
  [record](#the-record)

#### The login to GitHub

One GitHub App, installed on the account with all its repositories. So a new or renamed repo needs nothing more than
its name in `REPOS`.

- its id and private key are in `$XDG_CONFIG_HOME/crate/` (`~/.config` when unset): `github-app-id` and
  `github-app.pem`
- its permissions:

  | Permission | For |
  | --- | --- |
  | contents and workflows, read and write | the copy of main and its tags, the intake's fetch, a new repo's seed, an npm version's release |
  | commit statuses, read and write | the status |
  | pull requests and issues, read and write | the update bot: Renovate opens its pull requests, and reads issues before each repo |

- the update bot logs in as the same App, by `crate github-login get` at the start of each pass
- with `GITHUB_BASE=https://github.com/<owner>`, `crate init` makes `crate github-login` each bare repo's git
  credential helper for github.com. It signs a JWT with the App's key, asks for the token of the repo's installation,
  and keeps it in `$XDG_RUNTIME_DIR/crate/` until it has 10 minutes left
- a repo set up before with a deploy key loses it (`core.sshCommand`, `~/.ssh/crate-<repo>`). Its key on GitHub is
  then unused, for the owner to delete

#### The intake

An update bot (Renovate) proposes each change as a branch on the repo's GitHub copy, and never merges.

- `INTAKE` names those branches as git refspec sources, with a `^` one left out:
  `INTAKE="refs/heads/renovate/* ^refs/heads/renovate/major-*"`
- each `crate apply` fetches them into `refs/intake/`, and enters each head the queue has never held, as a push to
  `refs/queue/<sha>` would, under the door's rules. The record says `intake`
- a head enters once (its change's log is kept). So one that landed or was refused is not checked again, and a new
  push to the branch is a new head
- a head the door's rules keep out does not enter, and its status says why
- a head refused for a conflict conflicts with main itself. Once that main is green and copied, the branch conflicts on
  GitHub too, and the bot rebases it (Renovate's `rebaseWhen`, `conflicted` when it does not automerge): a new head
- a branch left out (a major) waits for a person to land it

#### The status

crate's verdict on a change from the intake is a commit status named `crate` on its head on GitHub, which the bot's
pull request shows.

- `pending` as it enters, then `success` (landed), `failure` (refused) or `error` (crate could not check it)
- it logs in as crate's GitHub App
- each post is on the record, layer `status`. A post that fails (no token, GitHub down) is recorded, and the change is
  decided all the same
- each `crate apply` makes each head on the intake's branches show its state: the change's verdict from its log,
  `pending` while it waits, or why the door keeps it out (`success`: on main already; `failure`: no history with main)
- it posts only a state that is not the last one posted on the head (`queue/<sha>.status`). So a post that failed, or
  a verdict given before crate posted statuses, is shown on the next apply, and one already shown is not posted again
- with no token, it posts nothing

## The ship

An `[[apps]]` with `publish`: crate publishes the image its check built and ran, with its run files beside it, so a
node runs what crate tested. Nothing on GitHub builds it again. It is the mechanism of the
[declared images](#declared-images), with the check's own build in place of a build of its own.

- the keep: a check that passes keeps the image of each app that it built, by the hash of the app's inputs:
  `localhost/crate-<repo>-app-<app>:<inputs hash>`
  - it is kept past its slot's removal, so it is there when main is green (after postsubmit, for a repo that has one),
    and for the checks of changes that do not touch the app
  - the image's `org.opencontainers.image.revision` is the commit the check ran. It is published, or run in a later
    check, only when that commit is on main (or in what is checked with it): a run that never landed may hold what was
    refused
  - an app that no change of the run touched, and that was built because it had no image, has its image kept as
    `<inputs hash>-checks`: the checks after it run it, and it is never published. So an app that landed before it
    shipped has nothing to publish until a change to its inputs
  - an app with no `publish` has its image kept for the checks alone
- the publish: `crate ship <bare>`, started by each green main beside the copy to GitHub, in its own process, so an
  upload never holds the queue. A land says it started. Its output is in `<bare>/crate/ship/run.log`
- the tag: the build number of the last main that changed the app's inputs, which is the count of main's first-parent
  commits up to it
  - the same inputs keep the same tag, so a change elsewhere in the repo publishes nothing
  - a later change has a larger number, so an update bot (Renovate) orders the tags as versions
- the image: pushed as `<publish>:<tag>`. No `latest`
  - its manifest carries the same three annotations as the run files: `org.opencontainers.image.revision` (the commit
    the check ran), `source` (the repo on GitHub, left out when there is no `github` remote) and `created` (the
    commit's time)
  - the keep sets them by name, so they replace the base image's own, and those of a build that podman had already made
    of the same files. podman 5.4 has no flag to drop the rest of a base image's annotations
  - the source is also the image's label
- the run files: the app's definition at the green main, as a `.kube` and the two files it plays
  ([The definition](#the-definition))
  - each `image:` of a `.yaml` that ends in `:VERSION` is stamped with `:<tag>`. A `VERSION` left after is refused
  - they are packed as one tar.gz that is the same bytes for the same files (sorted names, owner 0, time 0)
  - pushed with oras-go as an OCI artifact, `<publish>-quadlets:<tag>`: its layer `quadlets.tar.gz`
    (`application/vnd.oci.image.layer.v1.tar+gzip`), its artifact type `application/vnd.<app>.quadlets.v1`, its source
    the repo on GitHub, and its revision and created time the image's
- the pin line, printed and on the record: `<app> <tag> <publish>-quadlets sha256:<manifest digest>`. A node's releases
  file takes it: monkeydo fetches the manifest by that digest and saves the layer by its title
- the event: `published`, once, after the last of the apps a green main had to publish ([Events](#events)). A run in
  which one fails says nothing, and the start that publishes the rest says it, so an update bot never reads a part of
  a release
- the login: `$XDG_CONFIG_HOME/crate/push-auth.json` (`~/.config` when unset), in podman's `auth.json` format, with a
  token that may write the packages. Only the publishes and the dev image cache read it. No check, postsubmit or
  workspace mounts it
- a failed publish: the rule is a node's, so the green main is published
  - a publish that fails (no login, a registry that is down) is recorded, and main and the queue go on
  - the next green main, the worker's next start and `crate apply` try it again, with the same kept image. A newer
    green main takes the place of one not yet published
  - `<bare>/crate/ship/published` holds each `<publish>:<tag>` pushed, one a line. A file of one commit alone (the form
    before `[[apps]]`) is read as the repo's one app at that commit's build number, so no tag is pushed again
- the kept images that go, after each publish and by each `crate apply`: every one but that of the green main's inputs,
  and those of a commit after it (by the image's revision), which wait their turn
  - so a build a newer one superseded goes, and that of a run that passed and never landed
  - `crate apply` leaves them to a publish that runs

## Declared images

An image a repo publishes that is not its app: a node's bootc image, or an image a node runs, such as a custom Caddy.

```toml
[[images]]
publish = "ghcr.io/matta-kelly/caddy-cloudflare"   # its repository, no tag
containerfile = "images/caddy-cloudflare/Containerfile"
inputs = ["images/caddy-cloudflare"]               # the paths it is built from: they must hold the containerfile
point = "latest"                                   # a tag that follows its newest build; for a reader with no pin
test = "tests/image.sh"                            # run in each build, no network, on the commit's tree
```

- the build: a rootless `podman build` of the commit's tree as git holds it, never a checkout
  - each file has git's mode (0644, or 0755 for an executable), whatever the machine's umask
  - the build makes no `/etc/hostname` of its own (`--no-hostname`), so a `RUN` step that writes one keeps it
  - the same commit builds the same image anywhere
  - crate runs only `podman build`: no command of the repo's runs on the machine
- the check: a run whose changes touch an image's inputs builds it, after `scripts/check.sh` passes. It keeps it on
  this machine as `localhost/crate-<repo>-image-<name>:<hash of its inputs>`, once its test passed. A build that fails
  refuses the change. As with an app, what is kept is used only when the commit it was built from is on main
- the test: `test`, a shell command, runs in each build, with no network, at `/tmp/test`, the commit's tree. The image
  proves what it holds from inside, and nothing of the repo's runs on the machine. A test that fails refuses the
  change
- the tag: the build number of the last main that changed the inputs, as for an app ([The ship](#the-ship))
  - so a change elsewhere in the repo, a pin bump among them, publishes nothing. There is no loop where a pin's change
    rebuilds what it pins
- the publish: a green main pushes each image whose `<publish>:<tag>` is not published yet (the kept build, else one
  from that main), then moves `point` to it
  - from a process of its own (`crate images <bare>`), started by the land, the worker's start and `crate apply`
  - it logs in by the push login ([The ship](#the-ship))
  - its state is in `<bare>/crate/images`: `published` (each `<publish>:<tag>` pushed, one a line) and `run.log` (the
    runs' output)

## Declared artifacts

A program a repo publishes at each version of one of its packages, as an OCI artifact, for a node to pin: a node agent,
a CLI. A node fetches it by the OCI distribution API alone (its manifest by the pinned digest, then its layer), with no
container engine.

```toml
ship = "source"                              # the repo has versions ([The merge queue](#the-merge-queue))

[[artifacts]]
publish = "ghcr.io/matta-kelly/monkeydo"     # its repository, no tag: each version is one
containerfile = "release/Containerfile"      # the files of its last stage are the artifact
package = "."                                # the package whose versions it ships; "." when left out
```

- the build: a rootless `podman build` of the commit's tree as git holds it, as for an image
  ([Declared images](#declared-images))
  - the version (`1.4.2`, no `v`) is the build argument `VERSION`
  - the files of its last stage are written out (`--output type=local`). The last stage holds files alone, usually
    `FROM scratch` and a `COPY --from` of the build
  - the recipe proves what it builds: a stage that runs the program and compares what it says with `VERSION` fails the
    build when they differ
- the check: a run whose changes make a version of the package (the release's rule, from the commit types) builds the
  artifact with that version, after `scripts/check.sh` passes. It keeps it in `<bare>/crate/artifacts/kept`. A build
  that fails refuses the change. A run that makes no version builds nothing
- the artifact: `<publish>:<version>`, artifact type `application/vnd.<name>.v1`
  - one layer, `<name>.tar.gz` (`application/vnd.oci.image.layer.v1.tar+gzip`), with each file the same bytes for the
    same build (sorted names, owner 0, time 0, mode 0644, or 0755 for one that runs)
  - its source is the repo on GitHub, its revision the commit, and its created time the commit's
- the publish: started by the release that tags the version, from a process of its own (`crate artifacts <bare>`). The
  worker's start and `crate apply` also start it
  - it pushes the kept build, else one from the tag, by the push login ([The ship](#the-ship))
  - it prints and records the pin line, `<name> <version> <publish> sha256:<manifest digest>`, and says `published`
    ([Events](#events))
  - its state is in `<bare>/crate/artifacts`: `published` (each `<publish>:<version>` pushed, one a line) and
    `run.log` (the runs' output)

## The npm ship

`ship = "npm"`: each version of a package goes to npm as the tarball its check packed, so what npm serves is the tree
crate checked. Nothing on GitHub checks out, installs, builds or checks it again.

```
check packs the tarball ─► green main tags the version ─► crate npm puts it on the tag's GitHub release
                                                                     │ release: published
                                                                     ▼
                                                      the repo's workflow runs npm publish (OIDC)
```

- the pack: a check whose run makes a version of a package (the release's rule, from the commit types) packs it,
  after `scripts/check.sh` passes, in the tools member that ran it
  - `npm pkg set version=<version>`, then `npm pack`, in the package's folder
  - `npm pack` runs the package's own `prepack`, so a package whose files are built (`dist/`) builds them there,
    whatever sets the check ran
  - the tarball is kept in `<bare>/crate/npm/kept/<commit>-<tag>/`
  - a pack that fails refuses the change. A run that makes no version packs nothing
- the attach: started by the release that tags the version, from a process of its own (`crate npm <bare>`). The
  worker's start and `crate apply` also start it
  - once the tag is on GitHub, the kept tarball goes on the tag's GitHub release: made a draft, the file put on it,
    then published. So the workflow starts with the file there
  - a try that stopped half way is taken up by the next start
  - it logs in as crate's GitHub App ([The login to GitHub](#the-login-to-github))
  - a version with no kept tarball (tagged before crate packed it, or a machine that lost it) gets no release, and
    this is recorded. It is published by hand
  - its state is in `<bare>/crate/npm`: `released` (each tag handled, one a line) and `run.log` (the runs' output)
- the publish: the repo's own workflow, on `release: published`, publishes that file by npm's trusted publishing
  (OIDC, no token), with provenance
  - npmjs.com's Trusted Publisher for the package names the repo and the workflow's file
  - the workflows rule ([How the queue works](#how-the-queue-works)) allows this shape alone: no reusable workflow, no
    shell of its own, and each step one of these:
    - `actions/setup-node` (Node 24 or later, whose npm does trusted publishing)
    - a run whose each command, one a line, is `gh release download` of the release's files (not `--archive`, the
      source) or `npm publish` of a `.tgz`

```yaml
on:
  release:
    types: [published]
permissions:
  contents: read
jobs:
  publish:
    runs-on: ubuntu-latest
    permissions:
      contents: read
      id-token: write                # the OIDC token npm trades for a publish
    steps:
      - uses: actions/setup-node@<sha>
        with:
          node-version: 24
      - run: gh release download "$TAG" --repo "$GITHUB_REPOSITORY" --pattern '*.tgz'
        env:
          GH_TOKEN: ${{ github.token }}
          TAG: ${{ github.event.release.tag_name }}
      - run: npm publish ./*.tgz --provenance
```

## Events

crate says on its server what it did, so the step that follows need not wait for its timer. Each time an event
happens, a file under `$XDG_RUNTIME_DIR/crate/events` (`/run/user/<uid>` when unset) gets a line,
`<repo> <commit> <time>`. A systemd path unit that watches the file starts what follows. Nothing waits on an event,
and none is needed: each watcher's timer still runs.

| Event | Means |
| --- | --- |
| `published` | A release is whole in its registry, so an update bot can propose it. Said once, after the last push: for all the apps a green main publishes, for its declared images, for its declared artifacts, and for crate's own release |
| `mirrored-<repo>` | The repo's main went to its GitHub copy, so a node that pulls it can sync |

`$CRATE_EVENTS` moves the folder, so a test's runs reach no watcher.

## The record

The record is crate's account of what it did and how long each part took: one JSON line per step of a run, appended
as the step ends, and a total line when the run ends.

A run is one thing crate does: a check, a change's land through the queue, a postsubmit, an `up`, a copy to GitHub
(mirror), a release (a version, an app's publish, or an npm version's GitHub release), a push of dev images (cache), a
declared image's publish (image), a declared artifact's publish (artifact), or a commit status (status).

### The contract

A line is the drivetrain's `change_event`, version 1, and nothing else. The record has one vocabulary, with no mapping
layer between crate's lines and what Loki holds.

- crate is the one source of the contract: a JSON Schema, `internal/record/change-event.schema.json`, embedded in the
  binary (`record.Schema`). No other repo keeps a copy
- the Go type is `record.Line`, the emitter's side of it. A test checks each kind of line crate writes against it
- the format is a public interface: a change to it is a breaking change, a major version of crate
- `source` names every emitter of the drivetrain: `crate`, `monkeydo`, `renovate`, `bootc` and `registry`. crate emits
  `crate`
  - `registry` is a watcher of the registry (in dazoo). It writes the published line of each image GitHub builds, with
    `layer` `registry` and, in `observed_at`, when it saw the image
  - its totals need no `failed_check`, `reason` or `log_ref`. crate, monkeydo and bootc totals do
- where a reader finds the schema:
  - the install: a release holds it at `share/change-event.schema.json`, so
    `/usr/local/lib/crate/current/share/change-event.schema.json` is the current release's
  - a check and a workspace: crate mounts it read-only into every tools member at
    `/run/crate/change-event.schema.json`, and `CRATE_CHANGE_EVENT_SCHEMA` names that path. A repo's tests that emit
    or read the record validate against it there
  - the mounted file is the binary's own bytes (`$XDG_STATE_HOME/crate/change-event.schema.json`, written when they
    differ), so a check always reads the contract of the crate that runs it. A tools member made before this was
    mounted gets it at the next `up` or `run`

### Where the lines go

| Where | What |
| --- | --- |
| `<bare>/crate/log.jsonl` | the queue: each check, land, postsubmit, mirror, release, cache, intake and status of that repo |
| the journal, on the server | each line of the queue's record is also one journal entry, `SYSLOG_IDENTIFIER=crate`, with the JSON line as its message. The node's log shipper carries it (Loki: `{source="crate"}`) |
| `$XDG_STATE_HOME/crate/log.jsonl` (`~/.local/state` when unset) | a person: each `up` of that user |

- a person's lines are NOT change_events. They go to the person's own file only, never to the journal or Loki, and
  their layers (`work`, `attempt`) are not in the contract. They share the field names, so one reader reads both.
  Nothing validates them against the schema, and nothing ships them
- `CRATE_JOURNAL=off` keeps a server verb's record out of the journal. The shell suites and the Go tests set it, as
  their repos are not the server's. For the same reason they set `CRATE_EVENTS`, a folder of their own for the events
- the queue line: `crate apply` prints `crate: queue repo=<repo> depth=<changes> oldest=<seconds> worker=<what>` for
  each repo whose queue holds a change. So a queue that stops moving shows as a wait that grows in the server's log.
  `worker` is what apply did for it: `started`, `running` (one runs), `paused` (the machine is paused) or `error` (it
  could not tell, with the error on its own line). It is never empty

### The line

| Field | When | What |
| --- | --- | --- |
| `schema_version` | always | 1 |
| `ts` | always | when the step ended, UTC |
| `source` | always | `crate` |
| `event` | always | from the layer (below) |
| `layer` | always | the kind of run |
| `run` | always | its id |
| `step` | always | the step ([The steps](#the-steps)) |
| `verdict` | always | `pass`, `fail` (the change is wrong) or `error` (crate could not judge it: its machine failed, or it stopped the run itself). See [Whose fault](#whose-fault) |
| `duration_s` | always | the step's seconds |
| `repo`, `system`, `commit` | when the run has them | `commit` is the full sha the layer judged (below) |
| `landed`, `changes`, `app`, `version`, `ref`, `branch` | where they apply | below |
| `failed_check`, `reason`, `log_ref` | a fail or an error total line | below |
| `reason` | a pass that ran less than everything | what did not run, and why ([below](#what-was-skipped)) |
| `observed_at` | where it differs from `ts` | when the emitter saw the event. crate's own lines have none |

There is no free-text note: what a note held is a field of its own.

- `event`, from the layer:

  | Layer | Event |
  | --- | --- |
  | `intake` | `proposed` |
  | `check`, `land`, `postsubmit` | `landed` |
  | `release`, `artifact`, `image` (a declared image's publish) | `published` |
  | `mirror`, `cache`, `status` | `operation`: crate's own work, no hop of a change |

- `commit`
  - an `intake` and a `land`: the pushed sha. A land that passed has `landed`, the main sha its commit became
  - a `check`: the candidate main's sha, with `changes` the pushed shas it holds
  - a `postsubmit`, a `release` and the publishes: main's sha
- `app`, `version`, `ref` on a release or an artifact: the app, its tag, and the published artifact with its digest
  (`<publish>-quadlets@sha256:...` for an app). So the pin line `<app> <tag> <artifact> <digest>` is these three
- `app` is also on a `build` and an `app` step: the app's name
- `branch`: the update bot's branch, on an `intake` or a `status`
- `version` is as a pin names it, never with a tag's `v`: `0.9.24`, not `v0.9.24`. The record takes the `v` off
  (`record.PinVersion`) and the contract refuses it, so a release line, an artifact line and a node's pin join by the
  same string

### What was skipped

A check that did not run has no line, so it is never a pass. What was skipped is on a line of a run that did happen
([[[changes]]](#changes)):

- no check: the change has no `check` run. Its land's total has the `reason` `no check ran: README.md: [[changes]] notes`, with
  `; postsubmit did not run either` when that is so
- some checks: the check's total has the `reason` `only the checks <names> ran: ...`
- the contract has no verdict for a skip. The land's `pass` says that the change landed, and only the text of its `reason`
  that no check ran

```sh
# in Loki: the changes that landed with no check
{source="crate"} | json | layer="land" | step="total" | reason=~"no check ran: .*"
```

### A failed run

A fail or an error total line says three more things.

- `failed_check`: the step that failed. A check's own `test:<script>` step (a `crate-step:` line, below) when one
  failed, else the crate step (`setup`, `check`, `push`, `attach`, ...). A run with no step that failed names its
  layer
- `reason`: one line, at most 500 characters, of what broke and what to do
  - for a check or a postsubmit: the first failure its output marks, with its message and "(and N more)". The marks:
    a Go test's `--- FAIL: <Test>` with its indented lines (a nested subtest too), a `panic:`, a TAP or bats `not ok`
    with its `#` lines, an `error:` line, a compiler's `file:line:` error, or a package's `FAIL`
  - when no line marks a failure: the last meaningful lines of the failing step's output, never a stack trace
  - a failing `test:` step's reason is the lines it printed before its `crate-step:` line
  - a postsubmit's reason also says what became of it: the revert
- `log_ref`: `<node>:<absolute path>` of a file that holds that run's output and no other run's, under the logs' root,
  `/var/log/crate/<repo>/`
  - a check, postsubmit, mirror, release and the rest: `<layer>-<run id>.log`, made for each run
  - a land: the change's own log, `land-<sha>.log`, its output from entering the queue to its verdict
  - a failed run that printed nothing still has its file, holding its reason
  - on a machine with no logs' root (below), the path names a file that was never made

The logs' folder:

- dazoo makes `/var/log/crate` (crate's account, group `crate-logs`, mode 2750, setgid). So each folder and file crate
  makes under it has that group, and the agents on the node's other account read a failed run's log
- crate makes `<repo>/` and each log (0640) in place, so they have the group of the setgid root. It never changes a
  group or setgid: chmod(2) takes setgid off a folder when the caller is not in the folder's group, and crate's workers
  are not in it until their user manager restarts. So a mend never asks for it
- `crate apply` mends the modes. A log with another group (made outside the folder) is copied into a new file made in
  place and renamed over it, once it has been quiet for a minute
- crate never makes the root, and never writes a log into its account's home
- a machine without the root is not as dazoo declares. A check or postsubmit there records an `error` (`failed_check`
  `logs`, and the reason names the folder and dazoo's declaration). Its changes wait and are checked again. A push that
  would enter the queue is refused with the same reason
- `CRATE_LOGS` moves the root, for a test
- no run's output holds a value crate holds as a secret (the GitHub App's key, its installation tokens, the push login)
  or a Secret it mounts into a check, a postsubmit or a workspace (an app's `dev.yaml`). The file is written through a
  mask (`internal/secrets`) that replaces each with `***`. What a repo's own check prints is the repo's: crate masks
  only the values it knows
- the files are kept 30 days (`gate.OutputKeep`, as long as Loki keeps the line that names them). `crate apply`
  removes the older ones
- the old place, `<bare>/crate/output/`, holds what was made before the logs had their own root. It is not written now,
  and the sweep takes its files out as they age, until it is empty. A change that entered the queue before keeps its
  log, `<bare>/crate/queue/<sha>.log`, where it began

### The steps

In order. A step that does not run writes no line.

| Step | What |
| --- | --- |
| `wait` | a change's time in the queue before a run took it (a land) |
| `hold` | the wait for a slot on the machine |
| `image` | the dev image on this machine |
| `services`, `tools`, `setup` | a check and a postsubmit: `setup`, `services`, then `tools`. Else `tools`, then `setup` (a new tools member only) |
| `build` | an app's built image (a check and a postsubmit), one line for each app |
| `app` | an app started until healthy, one line for each app |
| `check` | `scripts/check.sh` |
| `test:<script>` | a step the check reports itself (below) |
| `revert` | postsubmit's revert of a red main |
| `artifact` | a declared artifact, built with its version, or kept from its check |
| `pack` | a package packed with its version, in a check of a repo with `ship = "npm"` |
| `attach` | an npm version's tarball put on its tag's GitHub release, which is then published |
| `push`, `run files` | an app's image, and its run files beside it (a release of an app with `publish`). Also a dev image the cache pushed by its hash |
| `point` | the cache's push of the green main's dev image as `:main` |
| `held` | the cache's ask of this machine's store for the dev images it holds (by the ledger). A line only when it errs |
| `total` | the run, its verdict the run's. A land's runs from entering the queue to its verdict |

- `test:<script>`: the check prints `crate-step: <name> <seconds> <pass|fail|error>` on its stdout. Each such line is a
  line of the run's record, with that name, so `just validate` shows each script's time and verdict. It is in the
  record and the journal, and not in the summary
- the summary: one line at the end of a run, in its output (the push, postsubmit's log, `up`'s stderr):
  `crate: hold 0s, image 2s, tools 1s, setup 61s, build 140s (shop), app 5s (shop), check 30s; total 242s, pass`
- a run with no total line was stopped
- a line crate cannot write is dropped: the record never fails a run

```sh
# the median of each step of a repo's checks
duckdb -c "select step, median(duration_s) from '<bare>/crate/log.jsonl' where layer = 'check' group by step"
# the last ten lands: commit, verdict, seconds from entering the queue to the verdict
jq -r 'select(.layer == "land" and .step == "total") | [.commit[:12], .verdict, .duration_s] | @tsv' <bare>/crate/log.jsonl | tail
# in Loki: what failed, and where its output is
{source="crate"} | json | schema_version="1" | step="total" | verdict!="pass"
```

## Changing crate

crate never lands through crate: it is the queue, so a broken change would block its own fix. A change goes straight
to GitHub's `main` once `just check` passes.

| Command | Does |
| --- | --- |
| `just build` | Builds an install's layout in `dist/crate`: `bin/crate`, `hooks/` and `share/change-event.schema.json`, as the release asset holds them |
| `just check` | `go vet`, `go test`, shellcheck, then the queue's tests (`test/*.test.sh`) on real git and podman, against the built install |
| `just release <major.minor.patch> [--dry-run]` | Publishes a version (below). `--dry-run` only builds `dist/crate-linux-amd64.tar.gz` |
| `just rollback <major.minor.patch>` | Moves the major tag, and its asset, back to that version |

`just release`:

- runs from a clean main that is GitHub's main, and runs `just check` first
- tags `v<version>` and moves the major tag to it
- puts `crate-linux-amd64.tar.gz` on the releases of both tags, and pushes the same files as the OCI artifact a server
  pins, `ghcr.io/matta-kelly/crate:<version>`
- needs `gh` logged in, and the push login (`~/.config/crate/push-auth.json`, a token with `write:packages`)
- writes crate's own published line to the record (layer `release`, app `crate`, its version, the artifact with its
  digest, the commit), so crate's own chain is whole. `CRATE_JOURNAL=off` keeps it out of the journal, as a test does
- a run that failed goes on from the step that failed: a tag at this commit is kept (its check passed), and a release
  already made gets its asset replaced

How the tests behave:

- each package and each shell suite that needs podman has an engine of its own for the run (`internal/enginetest`,
  `test/lib.sh`, `test/engine.sh`): a store, networks and locks in one folder of `/tmp`. So a run meets no workspace and no
  other run, and removes only what is its own
- the images they start from are those that `test/images` names by digest, in a store that only tests read
  (`~/.cache/crate/test-images/<hash of the list>`). The first engine that misses one pulls it. An engine can pull no
  other, and reads nothing of this machine's own images: a test that needs one more fails with its name
- the engine ends with the run, however that ends: a process of its own waits for the run's end of a pipe to close, so a
  KILL and the go test timeout are cleaned up after too. A shell suite that gets a KILL leaves its engine
- each test world has a dev image of its own (`localhost/crate-test/<world>`)
- a container of a test ends when it is told to (`trap 'exit 0' TERM`). podman waits 10 seconds for one that does not
- `internal/system` runs 8 tests at once, whatever the machine's CPUs

### What crate assumes of podman

Read this before you raise podman's version (5.4.2 now). The fast tests run a stand-in for podman that repeats what we
assume, so only a test on the real engine sees a change. Run `just check` with the new podman, then read the rows with no
test.

| What crate rests on | The test that fails when it is not so |
| --- | --- |
| A Pod that is stopped and started keeps its id, its containers and their environment | `TestAnEditRestartsTheApp` |
| `kube play` lets a container's `envFrom` win over its `env`, where Kubernetes lets `env` win | `TestANamePassedByNameWinsOverEnvFrom` |
| An init container runs at each start only by the annotation `io.podman.annotations.init.container.type: always` | `TestAnEditRestartsTheApp` |
| `kube play` takes a volume that is there with its data, and `--replace` and `pod rm` leave it | `TestCase7AStoppedPostgresKeepsItsRows` |
| `pod stop -t 10` lets Postgres end well | `TestCase7AStoppedPostgresKeepsItsRows` |
| A secret gives its value back (`secret inspect --showsecret`), and `create --replace` changes it | `TestAnEditRestartsTheApp` |
| An overlay mount (`:O`) of a check's base keeps what the check writes out of the volume | `TestACheckRunsSetupOncePerKey` |
| `image rm <name>` takes that name alone when the image has another | `test/ship.test.sh` ("goes by its own name alone"), `test/artifacts.test.sh` ("takes no other away") |
| `images --filter reference=` lists every name of a matching image, so crate reads each name itself | `test/ship.test.sh` ("goes by its own name alone") |
| A build that podman made before is given again with its old annotations, and one of a single `FROM` line is always a new image with the annotations it is given | `test/ship.test.sh` ("whose build podman had already") |
| The build cache takes a layer again only when the copied files are the same | `test/ship.test.sh` and `test/images.test.sh` ("a refused change") |
| `pod ps --format json` has `Status` `Running` or `Degraded`, and each container's `RestartCount`; a container that ended has pid 0 | `TestAServiceThatEndsIsNotWaitedFor` |
| `ps --external` gives what a killed podman left half made the state `storage` | `TestCase5AHalfMadeContainerIsNoHindrance` |
| podman's DNS server has a file for each network in `<run root>/networks/aardvark-dns`, and its process in `aardvark.pid` there | `TestCase5AfterAKillTheNextUpFinishes` |
| `--cgroup-parent` puts a container under crate's slice, with its limits | `TestAPlacementPutsMembersAndServicesUnderTheSlice` |
| An `--internal` network has no way out | `TestAnAttemptReachesItsServicesAndNothingOutside` |
| podman's DNS server reads its files again at a SIGHUP, and ends when there are none | `TestCase5AfterAKillTheNextUpFinishes`, by what a name answers after each kill (now and then: it needs a kill at the right moment) |
| `image exists` and `network exists` exit 1 for no, and another code for a failure | none: another code for no is an error that stops the verb, and removes nothing |
| A list names all there is or fails, also while podman stops a Pod | none: crate removes only what a list names, and by its own label. What a list left out is made again, over the same volumes |
| `resources.limits` of `kube play` takes its keys as device names, so crate refuses those but `cpu` and `memory` | none: a podman that reads fewer keys only makes the refusal needless |

The code's rules:

- limits: every outside call has one (`internal/limit`). `CRATE_LIMIT_SCALE` shrinks them for tests
- processes: every call runs in its own process group (`internal/process`), so a stopped call leaves nothing behind
