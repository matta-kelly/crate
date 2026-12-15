# crate

crate makes a repo's workspace: the running system of one change, from the repo's `crate.toml`. A person, a test, an
agent and the check each ask that system whether the change works. crate also keeps each repo's main on the server,
through a merge queue.

## A workspace

```
<name>-<folder>          the workspace's name: crate.toml's name and the checkout's folder (the name alone
                         when the folder is the name)
├── network              its own (isolate=strict); an attempt's has no route outside
├── services             a pod each, reached by name (postgres)
├── tools                the dev image and the checkout: where commands run
└── apps                 each [[apps]] a Pod of its own, <name>-<folder>-<app>, reached by its name (web)
    └── routes           one per port of each app, the first app's first port also at the workspace's own host:
                         <name>-<folder>.localhost:8080, <port name>.<name>-<folder>.localhost:8080; with the
                         machine's [router] domain, also https://<name>-<folder>.<domain> and
                         https://<port name>--<name>-<folder>.<domain>
```

`crate [-C <checkout>] <verb>` (`-h` or `--help`, before or after a verb, prints its usage and exits 0):

- `up [--attempt] [-e NAME]...`: make it, or start what stopped. A second `up` changes nothing. An attempt runs in a
  worktree of its own, with no route. Each `-e NAME` passes this shell's `NAME` to each dev server by name, as `run -e`
  does; the dev servers are made again to take it. Each `up` is a run on the person's [record](#the-record)
- `run [-e NAME]... [--] <argv...>`: run a command in the tools member, in the caller's folder. Its exit is the
  command's, its stdin is the caller's (a pipe as well as a terminal), and its stdout and stderr stay apart, so a
  program can drive the tools member. Each `-e NAME` passes this shell's `NAME` by name, so a secret's value is never
  in argv
- `url`: the workspace's URLs, one per line: with the machine's `[router] domain`, the HTTPS names the node's proxy
  serves; with none, the `.localhost` names
- `logs [tools|<app>|<service>]`: a member's output
- `services`: play the services again
- `down`: remove all of it. A second `down` changes nothing
- `name`: print the workspace's name

The apps, by kind:

- a person's workspace and an attempt: each app's `command`, its dev server, in the dev image with the checkout. An
  app with no command does not run there
- a check and postsubmit: each app whose inputs the change touched (postsubmit: since the last green main; all of them
  when none is green), its `build`, the image that ships, run as its definition says production runs it. An app the
  change did not touch is not built and not played, nor is an app of the workspace alone: no `build`, no `publish`
  and no `Containerfile` in its folder
- each app is its definition, played by `podman kube play` as one Pod, `<name>-<folder>-<app>`, reached by its name
  ([The definition](#the-definition)). Each waits until its health passes, for at most a minute. An app that stops,
  or is not healthy in time, fails `up` with its last output

## crate.toml

```toml
crate = "5"                     # the version of crate.toml this crate reads
name = "publicpersona"          # the repo's name: its workspace's and its dev image's
services = ".crate/pod.yaml"    # the services file, or no services

[tools]
setup = "pnpm install --frozen-lockfile"   # run once when the tools member is made; a check's, once per key
volumes = ["node_modules", ".next"]        # checkout folders kept in volumes; ["node_modules"] when absent
env = { POSTGRES_HOST = "postgres" }
fetch = "checks/pins"                      # prints what the check reads from a private registry: source and digest

[[apps]]                                   # one per app: the first app's first port is the workspace's own host
name = "publicpersona"                     # its Pod, its alias, its image and its pin line: unique across the fleet
folder = "deploy"                          # its definition: app.yaml, dev.yaml, and prod.yaml when it ships
build = "Dockerfile"                       # the image a check runs and that ships; <folder>/Containerfile when absent
command = "pnpm dev"                       # the dev server in a workspace; none: it does not run there
publish = "ghcr.io/matta-kelly/publicpersona"   # where it ships, no tag; none: it never ships
inputs = ["src", "package.json", "pnpm-lock.yaml"]   # the shared paths it reads

[dev]                                      # the dev image: the paths its hash covers
inputs = [".crate/Containerfile", "pnpm-lock.yaml", "package.json"]
```

- crate: `"5"`, the version this crate reads; any other, or none, is refused. Version 5 has no `[app]`, no
  `ship = "image"`, and no `env`, `health`, `ports`, `needs`, `quadlets` or `deploy` of an app: each is refused with
  what takes its place
- services: Pod documents, each named `WORKSPACE-<service>`. `WORKSPACE` becomes the workspace's name, and each pod
  joins the network as `<service>`. No `resources` limits. A volume is `<name>-<key>`
- fetch: a command, run in the tools member from the checkout with no login, that prints what the check reads from a
  private registry, one line each: its source and its digest (`sha256:<hex>`). The source is an OCI repository,
  fetched by the digest with all it refers to, or an https URL, a file. Before the check, and before each `crate run`,
  crate fetches each line with the account's own registry login (where podman keeps it: `REGISTRY_AUTH_FILE`, else
  `$XDG_RUNTIME_DIR/containers/auth.json`, else `~/.config/containers/auth.json`) into an OCI image layout, each blob
  proved by its digest. The tools member reads it read-only at `/run/crate/fetched`, which `CRATE_FETCHED` names, and
  never sees the login, so code in a change never holds a credential
- the confinement: the tools member (and the setup's prime, the smoke of a dev image, an image's `test`, the dev server
  and the workspace router) runs as container root with no user namespace, so its uid 0 is the account's own uid and
  its files are the account's, to delete with a plain `rm`. crate takes from it what it does not need:
  - every capability but `DAC_OVERRIDE` and `FOWNER` (a root that writes and chmods in the image's `node`-owned home,
    cache and tool folders) and `SETFCAP` (`unshare -r`, which maps uid 0 in a new user namespace). The router keeps
    `NET_BIND_SERVICE` alone, which Caddy's binary carries as a file capability
  - `no-new-privileges`, so a setuid or file-capability binary gains nothing by being run
  - at most 2048 tasks and the memory of crate.slice's line (`[slice] memory` of the machine file, a quarter of the
    machine's by default), with no swap beyond it. These are podman's own limits on the tools member, the prime, the
    smoke, the test and the router. The dev server and the services and apps a definition plays are put in a scope of
    their own by crate with no cgroup of podman's (so they stay in crate's slice), and podman then applies none of a
    container's limits to them, neither the definition's `resources` nor a pids limit (tried: `memory.max` stays `max`).
    So crate puts the same two limits, 2048 tasks and the memory line, on that scope (systemd's `TasksMax` and
    `MemoryMax`), for the pod's containers together, not one container. On a remote engine there is no scope, so no limit
  - what this breaks, for a repo's own scripts in the tools member and the dev server: `sudo`, `su` and `gosu` to
    another user (no `SETUID`, `SETGID`, and no privilege to gain); `chown` or `chgrp` to a uid other than the account's
    (no `CHOWN`); `tar -x` as root that restores the archive's owners (it tries `chown`; use `--no-same-owner`); a
    binary that needs a file capability or the setuid bit, such as `ping` or `newuidmap` (no new privileges); binding a
    port below 1024 where the kernel's `ip_unprivileged_port_start` does not allow it (no `NET_BIND_SERVICE`); a
    signal to a process of another uid (no `KILL`); a chroot (no `SYS_CHROOT`); `mknod`. The checks of the 14 repos of crate's own runs
    pass without any of these
  - the dev server's Pod is refused (`crate up` says so) when its definition sets `hostNetwork`, `hostPID`, `hostIPC`,
    `shareProcessNamespace`, `hostUsers`, the Pod's own `securityContext`, a `hostPath` volume (crate adds its own, the
    checkout and the mounts), a `hostPort`, or any annotation but `io.containers.sdnotify` (an allow-list: a podman or a
    Kubernetes seccomp annotation is refused with the rest). What it names of the account's, and not of the workspace's,
    is made the workspace's own: a `persistentVolumeClaim` and a secret that `dev.yaml` does not make take the Pod's name
    (`<system>-<app>-<name>`, whatever the name begins with: another workspace's `board-web-api-token` is renamed in the
    Pod `board-web` too, and the safety net compares the exact names this render made), so the play makes an empty volume of its own and finds no
    secret, and nothing of the account's store or of another repo's volume is read. An `imagePullSecrets`, or a
    `resources` key but `cpu` and `memory`, is refused (podman 5.4.2's kube play reads the keys of `resources.limits` as
    device names, and sets up the CDI device one names: tried, an unresolvable one fails the start). The 14 repos'
    definitions set none of the refused things; four name a claim or a secret that is now private to the workspace, and
    three have `io.containers.sdnotify`. A definition in a check or a postsubmit is the one production runs, and is not refused
    A renamed claim has the life of crate's own workspace volumes (the `[tools]` volumes and a service's): it is made by the
    first `crate up`, kept while the workspace is up and over a second up, and removed by `crate down`, so a down and an up
    again leave neither its data nor `node_modules`. No code moves the data of a claim: the
    first up after this change makes an empty private volume, and the repo's earlier dev data stays, unread, in the old
    account-wide volume (board: `board-data`, loke: `loke-data`, sysmantic-shop-tools: `sst-state`). hearsay-bay's
    optional secret `hearsay-bay` is absent in a workspace
- the tools member's volumes: `<name>-<folder>`, the folder's leading dots taken away and each other character not
  `a-z` or `0-9` made `-`
- `[[apps]]`: the repo's apps, each its own Pod, built, played and shipped on its own
  - name: `a-z`, `0-9` and `-`. When the app ships, the last part of `publish` is its name
  - the inputs: the folder, `build` and `crate.toml`, always, and the shared paths `inputs` names. A change to one
    of them checks the app, and its image's tag is the build number of the last main that changed one
    ([The ship](#the-ship)). A one-app repo whose `inputs = ["."]` is checked and tagged by each main
  - the ports: each app's are its own, and their names are unique across the repo's apps, as each is a route's label
    (`<port>--<workspace>`)
- the tools member reaches each app the system runs by its name, and by `CRATE_APP_URL_<APP>`, the app's name in upper
  case with each `-` a `_` (`http://<name>-<folder>-<app>:<first port>`). A browser test opens it: Chrome sends a
  top-level domain alone (`web`) to https
- another workspace's app: a person's workspace with routes has `CRATE_ROUTER` in the tools member and each dev server,
  the router's URL on its network (`http://workspace-router`). A request there with the other workspace's host (the
  host of the first line of its `crate url`) reaches that app. Each workspace's own network keeps the rest apart; a
  check and an attempt have no router
- a built app needs at least one port. The dev image needs the tool a livenessProbe calls (`wget`) when the dev server
  runs it
- the merge queue's keys: `crate`, `image`, `timeout`, `batch`, `ship`, `packages`, `postsubmit`, `postsubmit_timeout`
  ([The merge queue](#the-merge-queue)). `ship` names only how a version ships (`npm`, `source`); an app with
  `publish` ships whatever it says ([The ship](#the-ship))
- `[[images]]`: the images the repo publishes for a node or another repo to pin ([Declared images](#declared-images))
- `[[artifacts]]`: the programs the repo publishes at each version, for a node to pin ([Declared artifacts](#declared-artifacts))

## The definition

An app's `folder`: the app as a workspace, a check and production each run it, in Kubernetes YAML, the format podman
plays by hand (`podman kube play`) and under systemd (a `.kube` Quadlet).

```
<folder>/
├── app.yaml     the app: one Pod, its containers and init containers, their images (<publish>:VERSION), ports,
│                livenessProbe and securityContext, and each value (configMapKeyRef) and secret (secretKeyRef, or a
│                secret volume's secretName) by name
├── dev.yaml     a workspace's and a check's values, a ConfigMap, and secrets, a Secret, each named as app.yaml names them
├── prod.yaml    when it ships: production's values, a ConfigMap. Its secrets are the node's own podman secret of the
│                same name
├── <name>.kube  optional, when it ships: the app's unit settings (UserNS, registry login, start on boot)
└── Containerfile  its build, unless build names another
```

- the play: app.yaml with dev.yaml, as one file of crate's alone, on the system's network as `<app>` and
  `<name>-<folder>-<app>`. Each name podman keeps is the system's and the app's: the Pod `<name>-<folder>-<app>`, each
  Secret `<name>-<folder>-<app>-<its name>` (and a secret volume's, which podman makes as a volume of that name), so
  two workspaces of one repo never meet, and two apps' secrets of one name never meet
- the binding: each key app.yaml names, a deploy must give. podman refuses a play that lacks one, and names it
- a check and postsubmit: the app's `build`, the image that ships, in place of each image that ends in `:VERSION`, run
  as the definition says production runs it
- a person's workspace and an attempt: every container in the dev image, the checkout its working folder, its volumes
  mounted, as container root (the account's own uid on the host, no user namespace), with a securityContext that
  drops every capability but the tools member's (below) and allows no privilege escalation. The app's container, the first, runs the app's `command`;
  an init container runs its own command from the checkout, so a relative command (`db/migrate.sh`) runs the change's
  file. The app's container takes `up -e` (its value is written to the play's file, never to argv) and `CRATE_ROUTER`
- a linked worktree's workspace: its main clone's git folder too, read-only at the same path, as the queue's check
  mounts the bare repo, since the worktree's `.git` points into it. So git reads in the workspace; a commit is made outside
- a second `up`: the tools member stays when this up would make it the same way, and is made again when not (a new
  dev image, a mount, an env; the `crate.spec` label holds the hash of how it was made), its volumes kept, so setup runs
  once more
- the health: the app's container's livenessProbe, which crate runs as in [A workspace](#a-workspace)
- the ports: the app's container's named ports: the routes, `CRATE_APP_URL_<APP>`, and the one a built app must have
- the ship: app.yaml as `<app>.yaml` and prod.yaml as `<app>.prod.yaml`, each `image:` that ends in `:VERSION`
  stamped, and `<app>.kube`, the Quadlet that plays them (`Yaml=`, `ConfigMap=`), so each app's files sit beside every
  other app's in a node's Quadlet folder ([The ship](#the-ship)). An app's own `<app>.kube` ships as it is, if its
  `[Kube]` names exactly those two files. The node's drop-in, `<app>.kube.d/<app>.conf`, adds the node's own lines:
  network, port, order
- a definition that is not one Pod with a container, or values that are not ConfigMaps and Secrets, fail `up` and
  say why

## The machine

crate bounds its own work on every machine it runs on, with no tuning: one line under all of it, an order between its
kinds, and a count of each. Root's settings (dazoo on the server, deeotee on the laptop) are a backstop for the work
crate does not run.

- the line: crate's own slice, `CRATE_SLICE` (`crate`) under the user's manager, gets a `MemoryHigh` (a quarter of the
  machine's memory, or the machine file's `[slice] memory`), and a `CPUWeight` and an `IOWeight` of 50, below a sibling's
  100. Past the line, the kernel reclaims and slows crate's own work, and kills nothing, so crate's memory and its page
  cache never press on the desktop or a node's other services. The line also holds crate's unwritten data to a share
  of it (about 0.6, measured). The properties are `--runtime`, set again by each process's first placement
- the controllers: the line needs cpu, io and memory delegated to the user's manager. A slice that lacks one fails the
  placement, and the error names root's fix, so crate never runs unbounded without saying so
- the order: each kind gets a slice under crate's own with a `CPUWeight`: a person's work, then a check, then
  postsubmit and attempts
- the scope: every podman call that writes the store, or starts what does (a pull, a build, a container's run or
  create, a kube play), runs as `systemd-run --user --scope` in the system's slice. So podman's own work, a layer's
  unpack and commit, is the slice's, and not the caller's. The containers it starts get the slice as their
  `--cgroup-parent`
- the count: `[count]` says how many checks, postsubmits and attempts run at once. Past it, one waits its turn, at most
  an hour. A slot is a file under `$XDG_STATE_HOME/crate/slots/<kind>/`
- the machine file: `/etc/crate/machine.toml` (`CRATE_MACHINE`) holds crate's keys alone, `[count]`,
  `[slice] memory` (a share, `"25%"`, or a size, `"8G"`), `[router] address` (the IP the workspace router
  listens on, such as the node's mesh address, so the node's proxy reaches it) and `[router] domain` (the name the
  node's proxy serves the router at, over HTTPS, under one wildcard name, `*.<domain>`: each workspace answers at
  `<workspace>.<domain>`, and each route at `<route>--<workspace>.<domain>`, one label each, so the wildcard covers
  them), and a key crate does not know is an error. No file is the defaults: a count of 1 for each kind, a quarter
  of the memory, the router on 127.0.0.1, and no domain
- crate's own lasting processes: a queue worker, a postsubmit, a publish or the dev image cache, detached from the push
  or the unit that starts it, runs as a service of the user's manager in crate's slice, so the end of a oneshot unit (a
  timer's `crate apply`) does not stop it. The start waits until it runs: a manager that does not answer, or a service
  that does not start, fails it, and the error says so
- a remote engine (`CONTAINER_HOST`): its work runs on the engine's machine, so crate places nothing, holds nothing,
  and says so once

## The dev image

`crate dev-image <hash|ref|local> [--rev <commit>]`: one image per hash of the repo's `[dev] inputs`, in ghcr as
`ghcr.io/matta-kelly/<name>-dev` (or `[dev] image`). A repo declares `name` and `[dev] inputs`; crate guesses neither,
and refuses a `crate.toml` that lacks one, in the queue too.

- `hash`: the hash of the inputs at the commit
- `ref`: `<image>@<digest>` of `<image>:<hash>`, else of `<image>:main`. Never builds
- `local`: put `<image>:<hash>` in this machine's store: its copy, a pull, or a build with no push
- the smoke: a build is kept only when `[tools] setup` passes in it with no network, on a copy of the commit's tree, so
  the image holds what the lockfiles name and a workspace's setup downloads nothing. A repo with no setup has no smoke

```
the cache: the registry holds each dev image by the hash of its inputs, so its copy is the same image on every machine
├── the writer: the merge queue on the server, alone
│   ├── a check or postsubmit that makes a dev image starts crate cache <bare>, which pushes it by its hash at once, in
│   │   a process of its own, so an upload never holds a check. An image whose change never lands is pushed too: it
│   │   is addressed by hash, so it misleads no one
│   └── a green main pushes its own image again as <image>:main, the image `ref` falls back to
├── the readers: every other machine. `local` pulls by the hash, and builds only an image no check has made yet: the
│   change that edits an input, in its author's workspace
└── a push that fails (no login, a registry that is down) is recorded, and tried again by the next check, the next
    green main, the worker's next start and crate apply. The writes need podman alone, logged in by the ship's login
```

The cache's state lives in `<bare>/crate/cache`: `pushed` (each hash pushed), `main` (the hash `:main` is), `run.log`.

The ledger: crate's own list of the dev images it made or pulled on a machine, never a copy of the store. Each dev
image `local` puts in the store is one line of `$XDG_STATE_HOME/crate/dev-images` (`<image>:<hash>`). Each read asks
the store about an entry and drops it when the store lost it. A missing file is an empty ledger, and a corrupt one is
made again empty, with a `held` error line on the person's record: it never needs a hand fix, and nothing on a verdict
depends on it (a check looks its image up by name, and pulls or builds it by hash). crate asks the store about those tags by name (`podman image exists`), and never lists it: the cache
pushes what the ledger holds and the store has, and `local` removes the repo's other hashes by the ledger. A listing
(`podman images`) reads every image of the store with its size, so it waits for any write to the store (a prune, an
`image rm`, a build's commit), and a call of crate that only wanted a name waited with it, past its limit
(`podman images did not finish within 30s`, on a machine that runs many builds). A lookup by name waits as well, and
the rule for every lookup of the store (`image exists`, `network exists`, `inspect`, `tag`, `image rm`) is one: an ask that
passes `limit.Podman` (30 s) is "not known yet", never a failure and never a "no". A caller has one budget of waiting for a busy
store, `limit.Busy` (15 min), for all its asks together, and spends only the time of asks that got no answer. The queue's check takes one at its top, and its image, its up, its down and the builds of its images and
artifacts after it all wait within it; a postsubmit takes one for its run; the cache, the ship and the images publish
each take one for a run. They ask again until it is spent, and are stopped by the end of their context;
so a busy store fails none of them and holds none longer than the budget. A "not known yet" is an error of the machine,
never a verdict on the change. At the end of its `timeout` a check failed only if its own time reached the limit, its own
time being the time it ran less the time its asks waited for a store that did not answer; a check that waited most of its
time for the store and was then stopped is an error, and one that ran its whole time is a fail, whatever the store did. Whether the engine is remote is asked at the start of an up, within that budget, and never while another
caller waits for the answer. The starts of the side jobs (the cache, the publish) and
every clean-up (the older dev images, the kept images of the ship) ask once, start or remove nothing on a "not known
yet" and record nothing, and the next start asks again; a slot whose
network is not known yet stays held; the probe of a paused machine counts a busy store as an answer for its `image exists` only: a busy store is a
working one. Its `podman info` and its network made and removed that pass the limit are an error as before, so a machine
whose podman does not answer them stays paused, and `crate apply` probes it again. A real failure of the ask is an
error as before. A
tag the store lost leaves the ledger when the cache next asks for it. An image of a version before the ledger is not in
it: the nightly prune takes it.

## The merge queue

A repo's main lives in a bare repo on the server, and moves only to a tree that passed its check. Only the queue moves
it: a change enters the queue, the queue checks it on top of the changes ahead of it, and lands it when it passes.

`crate land [--no-wait]`, in a checkout whose remote `server` is the bare repo, is how a change lands: HEAD enters the
queue, and the push prints the check's output and the verdict. Landed, it exits 0, HEAD's branch moves to main, and the
repo's main checkout fast-forwards; a linked worktree that landed is removed, with its workspace and its branch,
unless it holds a change or an untracked file, which keeps it and says so; not landed, it exits 1. `--no-wait` returns once HEAD is queued. A change already
in the queue is waited for.

```
the merge queue: main moves only to a tree that passed, and only the queue moves it
├── the door (pre-receive): what a push may do
│   ├── refs/queue/<sha>: the change enters the queue; <sha> is its commit, which shares history with main
│   ├── :refs/queue/<sha>: it leaves the queue
│   └── main is never pushed, nor refs/landed; a version tag is refused; other branches are free, and kept
├── the queue: its changes in order, each held by its ref until its verdict
├── the worker: one per repo, while changes wait
│   ├── runs side by side, as many as the machine's [count] check, each in its own slot: a worktree
│   │   (runs/<n>) and a system (crate-<repo>-check-<n>) whose tools volumes hold its setup
│   ├── a run checks up to `batch` waiting changes (4 by default), on the tip of the run ahead: so each run checks
│   │   what main will be. A change on that tip moves it there; any other has its commits rebased onto it, its author
│   │   kept and crate the committer
│   ├── a conflict: decided on main alone, as a merge queue reports one only on the branch's own tip
│   │   ├── a change that does not apply on main leaves, with the files it conflicts on
│   │   └── a change that does not apply on a change ahead of it (in its batch, or in a run ahead) waits for that
│   │       change to land or leave, and no run starts behind it until then. Its log says so
│   ├── the head run passes: main moves to its tip by compare-and-swap, and its changes land. Then postsubmit, when
│   │   the repo has one; once main is green, the copy to GitHub and the release
│   ├── a run fails: the runs behind it start again without it. Its failure counts once every run ahead has passed;
│   │   then a change checked alone leaves, and a batch is checked again in halves until the culprit is alone
│   └── a run errs: crate could not check it, so it decides nothing. Its changes stay at the front, unsplit, and
│       are checked again (see whose fault, below)
└── the verdict: the push waits, printing its change's output until its last line,
    `crate: landed <sha> as <main>` or `crate: not landed: <why>`; `git push -o crate.wait=no` returns once queued.
    A change that lands is kept as refs/landed/<sha>, at the main commit it landed as: the verdict a client reads
```

- the check: `scripts/check.sh` in a workspace of kind check (its services, its tools member on the repo's `image`, its
  built app), with `CHECK_BASE` the run's base, within `timeout` seconds (900 by default)
- the workflows rule: crate is the only build and check of a repo it serves, so GitHub never holds a second check that
  can disagree with the gate. A run whose changes add or change a GitHub Actions workflow (`.github/workflows/*.yml`
  or `*.yaml`) that does more than publish what crate made is refused, before its check, as the change's fault. The
  one shape allowed is publish-only ([The npm ship](#the-npm-ship)). A workflow the changes delete, or leave as it is,
  is not read
- a check's setup runs once per key: the image (a dev image's tag is the hash of `[dev] inputs`), `[tools] setup`,
  `volumes` and `env`. The slot's kept volumes are its bases. Setup fills them once, from a read-only checkout, and
  each check mounts them as overlays (podman's `:O`): it reads what setup made, and what it writes is gone with it. So
  every check starts as if setup had just run. A setup that writes outside its volumes (a `prepare` that builds into
  the checkout) cannot fill a base: its key runs setup in each check's tools member, as a workspace does. The same
  for postsubmit
- `crate queue <bare>`: the queue, each change's place and what it is doing. `crate queue <bare> jump <sha>`: the
  change goes first, checked alone, and every run starts again behind it
- a worker that stopped starts again with the next push, the next wait, or `crate apply`
- a worker keeps the release it started as only while that release is the current one. crate's install is a folder
  for each version beside a link named `current` (`/usr/local/lib/crate/<version>`, `/usr/local/lib/crate/current`). A
  worker looks at that link while it works: once it names another version, the worker takes no more runs, ends those
  it has, and replaces itself with the current release's binary (the same process and unit, the same arguments). So a
  queue that is never empty still moves to a new release after one change's runs, and the changes that waited are
  checked by the new binary. A worker whose install has no such link goes on as it is
- whose fault: a run ends in pass, fail or error (`internal/fault`). A fail is the change's own: its crate.toml or
  services file, its dev image's build or smoke, its setup, an app's build or health, its check.sh's
  exit, its check past `timeout`, a conflict. Anything else is an error: crate's machine failed (podman, a pull, the
  network, a slot, a tree, the cache). Only the change's own failures are marked, so a failure nobody marked is never
  blamed on a change
  - how crate decides: `record.VerdictOf(err)`, for each step and each run, in every layer. An error is a fail only
    when it is marked as the change's own (`fault.Change`, `fault.Own`); any other is an error, so a podman or git call
    that times out or fails, a registry that does not answer, the cache, a slot and the machine are errors by default,
    and a new failure of crate's own can never read as a verdict on a change. The failed step is the line's
    `failed_check` and its reason names the machinery (`podman info did not finish within 30s`). A check
    script that exits non-zero, a check past its `timeout` and a land that does not apply stay fails
  - what crate land says: a change that is not landed because of an error says `crate land: <sha> was not checked:
    crate could not check it, and the change is not at fault ... Land it again`; one the check rejected says `did not
    land ... Fix it, commit, and land again`
  - an error rejects nothing and splits nothing: the run's changes stay at the front and are checked again, and each
    change's log says why it waits. A change with 3 errors of its own, on a machine that is not paused, leaves with
    `crate: not landed: error: crate could not check it 3 times (<why>); land it again`
  - the pause: the machine counts errors in a row, for all its repos (`$XDG_STATE_HOME/crate/health.json`). The 3rd
    pauses it: no run starts, the workers stop, `crate land` and `crate queue` say why. A pass sets the count back.
    Each `crate apply` probes a paused machine (`podman info`, `podman image exists` of a name that is not there, a network made and removed); when the
    probe passes, the machine is well again and the workers start
  - postsubmit that errs neither reverts nor goes green: `crate apply` runs it again, up to 3 times
- postsubmit: the slow sets, in a workspace of kind postsubmit, after main moves, one run at a time. Red puts a revert
  to the last green main first in the queue
- green: a main that passed every set it has, the gate's and postsubmit's. A repo with no postsubmit is green as it
  lands. Only a green main is copied to GitHub and released, so GitHub, and whatever builds or deploys from it, never
  sees a main postsubmit failed: a red main stays on the server until its revert lands, and the copy after that carries
  both
- release: each green main tags a version of each of `packages` whose files changed since its last version and whose
  commits ask for one (Conventional Commits as semver; before 1.0.0 each bump moves down a place). The tag is the
  truth, and `ship` names how it publishes: `npm`, the tarball its check packed, from the tag's GitHub release
  ([The npm ship](#the-npm-ship)); `source`, the tag alone. crate copies each tag to GitHub alone (GitHub starts
  nothing for a push of more than three tags). An app's
  image has no version: crate ships it itself, by a build number, whatever `ship` says ([The ship](#the-ship)). A
  package's first version is tagged by hand in
  the bare repo: `git -C <bare> tag v<version> <commit>`
- `crate init <bare> [<github url>]`: put the hooks on a bare repo: the install's, by the path crate was run by, so
  through a link to the install (`/usr/local/lib/crate/current`) the hooks follow it to each new version. `crate apply <file|->`: make a server match its
  declaration (`GIT_HOME`, `GITHUB_BASE`, `REPOS`, `INTAKE`). A new repo's main is seeded from GitHub's. crate's own
  version is its install's
- the login to GitHub: one GitHub App, installed on the account with all its repositories, so a new or renamed repo
  needs nothing more than its name in `REPOS`. Its id and private key are in `$XDG_CONFIG_HOME/crate/` (`~/.config`
  when unset): `github-app-id` and `github-app.pem`. Its permissions: contents and workflows, read and write (the copy
  of main and its tags, the intake's fetch, a new repo's seed, an npm version's release), and commit statuses, read and write (the status). The
  update bot logs in as the same App, by `crate github-login get` at the start of each pass, so the App also has pull
  requests and issues, read and write: Renovate opens its pull requests, and reads issues before each repo. With
  `GITHUB_BASE=https://github.com/<owner>`, `crate init` makes `crate github-login` each bare repo's git credential
  helper for github.com: it signs a JWT with the App's key, asks for the token of the repo's installation, and keeps it
  in `$XDG_RUNTIME_DIR/crate/` until it has 10 minutes left. A repo set up before with a deploy key loses it
  (`core.sshCommand`, `~/.ssh/crate-<repo>`); its key on GitHub is then unused, for the owner to delete
- the intake: an update bot (Renovate) proposes each change as a branch on the repo's GitHub copy, and never merges.
  `INTAKE` names those branches as git refspec sources, a `^` one left out: `INTAKE="refs/heads/renovate/*
  ^refs/heads/renovate/major-*"`. Each `crate apply` fetches them into `refs/intake/` and enters each head the queue has
  never held, as a push to `refs/queue/<sha>` would, under the door's rules; the record says `intake`. A head enters
  once (its change's log is kept), so one that landed or was refused is not checked again, and a new push to the
  branch is a new head. A head the door's rules keep out does not enter, and its status says why. A head refused for a
  conflict conflicts with main itself, so once that main is green and copied, the branch conflicts on GitHub too, and
  the bot rebases it (Renovate's `rebaseWhen`, `conflicted` when it does not automerge): a new head. A branch left out
  (a major) waits for a person to land it
- the status: crate's verdict on a change from the intake, as a commit status named `crate` on its head on GitHub,
  which the bot's pull request shows: `pending` as it enters, then `success` (landed), `failure` (refused) or
  `error` (crate could not check it). The login: crate's GitHub App (the login to GitHub, above). Each post is on the record, layer
  `status`; one that fails (no token, GitHub down) is recorded, and the change is decided all the same
  - each `crate apply` makes each head on the intake's branches show its state: the change's verdict from its log, or
    `pending` while it waits, or why the door keeps it out (`success`, on main already; `failure`, no history with
    main). It posts only a state that is not the last one posted on the head (`queue/<sha>.status`), so a post that
    failed, or a verdict given before crate posted statuses, is shown on the next apply, and one shown is not posted
    again. With no token, it posts nothing

`hooks/` holds two one-line scripts that run `crate hook <name>` from the install beside them. The queue's state lives
beside each bare repo, in `<bare>/crate`: `queue.json`, each change's log and its last status posted in `queue/`, the
runs' worktrees, the worker's log, postsubmit's, the ship's, and the [record](#the-record).

## The ship

An `[[apps]]` with `publish`: crate publishes its image, the one its check built and ran, with its run files beside
it, so a node runs what crate tested. Nothing on GitHub builds it again. It is the mechanism of the
[declared images](#declared-images), with the check's own build in place of a build of its own.

- the keep: a check that passes keeps the image of each app it built that ships, by the hash of the app's inputs,
  `localhost/crate-<repo>-app-<app>:<inputs hash>`, past its slot's removal, so it is there when main is green, after
  postsubmit for a repo that has one. The image's `org.opencontainers.image.revision` is the commit the check ran. An
  app with no publish keeps nothing
- the publish: `crate ship <bare>`, started by each green main beside the copy to GitHub, in its own process, so an
  upload never holds the queue. A land says it started; its output is in `<bare>/crate/ship/run.log`
  - the tag: the build number of the last main that changed the app's inputs, the count of main's first-parent
    commits up to it. The same inputs keep the same tag, so a change elsewhere in the repo publishes nothing. A later
    change has a larger number, and an update bot (Renovate) orders the tags as versions
  - the image: pushed as `<publish>:<tag>`. No `latest`. Its manifest carries the same three annotations as the run
    files: `org.opencontainers.image.revision` (the commit the check ran), `source` (the repo on GitHub, left out when
    there is no `github` remote) and `created` (the commit's time). The build sets them by name (`podman build
    --annotation`), so they replace the base image's own; podman 5.4 has no flag to drop the rest of a base image's
    annotations. The source is also set as the image's label
  - the run files: the app's definition at the green main as a `.kube` and the two files it plays
    ([The definition](#the-definition)), each `image:` of a `.yaml` that ends in `:VERSION` stamped with `:<tag>`. A
    `VERSION` left after is refused. They are packed as one tar.gz that is the same bytes for the same files (sorted
    names, owner 0, time 0), and pushed with oras-go as an OCI artifact, `<publish>-quadlets:<tag>`: its layer
    `quadlets.tar.gz` (`application/vnd.oci.image.layer.v1.tar+gzip`), its artifact type
    `application/vnd.<app>.quadlets.v1`, its source the repo on GitHub, its revision and created time the image's
  - the pin line, printed and on the record: `<app> <tag> <publish>-quadlets sha256:<manifest digest>`. A node's
    releases file takes it (monkeydo fetches the manifest by that digest and saves the layer by its title)
  - the event: `published`, its line `<repo> <app> <tag> <commit>`, one for each app ([Events](#events))
- the login: `$XDG_CONFIG_HOME/crate/push-auth.json` (`~/.config` when unset), podman's `auth.json` format, with a
  token that may write the packages. Only the publish and the dev image cache read it; no check, postsubmit or
  workspace mounts it
- the rule is a node's: the green main is published. A publish that fails (no login, a registry that is down) is
  recorded, and main and the queue go on. It is tried again, with the same kept image, by the next green main, the
  worker's next start and `crate apply`; a newer green main takes the place of one not yet published.
  `<bare>/crate/ship/published` holds each `<publish>:<tag>` pushed, one a line. A file of one commit alone, the form
  before `[[apps]]`, is read as the repo's one app at that commit's build number, so no tag is pushed again
- the kept images that go: after each publish, every kept image but those the green main has yet to publish, and
  those of a commit after it (by the image's revision), which wait for their turn. So what was published goes, and what
  never will be: a build a newer one superseded, a run that passed and never landed. An app with no kept image for
  the green main's inputs (one that landed before it shipped) has nothing to publish; the next change to its inputs has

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

- the build: a rootless `podman build` of the commit's tree as git holds it, never a checkout. Each file has git's
  mode (0644, or 0755 for an executable) whatever the machine's umask, and the build makes no `/etc/hostname` of its
  own (`--no-hostname`), so a `RUN` step that writes one keeps it. The same commit builds the same image anywhere.
  crate runs only `podman build`: no command of the repo's runs on the machine
- the check: a run whose changes touch an image's inputs builds it, after `scripts/check.sh` passes, and keeps it on
  this machine as `localhost/crate-<repo>-image-<name>:<hash of its inputs>`. A build that fails refuses the change
- the test: `test`, a shell command, runs in each build, with no network, at `/tmp/test`, the commit's tree: the image
  proves what it holds from inside, and nothing of the repo's runs on the machine. A test that fails refuses the change
- the tag: the build number of the last main that changed the inputs, the count of main's first-parent commits up to
  it. The same inputs keep the same tag, so a change elsewhere in the repo, a pin bump among them, publishes nothing:
  no loop where a pin's change rebuilds what it pins. A later change to the inputs has a larger number, so an update bot
  orders the tags as versions
- the publish: a green main pushes each image whose `<publish>:<tag>` is not published yet, the kept build, else one
  from that main, then moves `point` to it, from a process of its own (`crate images <bare>`), started by the land, the
  worker's start and `crate apply`. It logs in by the push login ([The ship](#the-ship)). Its state is in
  `<bare>/crate/images`: `published`, each `<publish>:<tag>` pushed, one a line; `run.log`, the runs' output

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
  ([Declared images](#declared-images)), with the version (`1.4.2`, no `v`) as the build argument `VERSION`, and the
  files of its last stage written out (`--output type=local`). The recipe proves what it builds: a stage that runs the
  program and compares what it says with `VERSION` fails the build when they differ. The last stage holds files alone,
  usually `FROM scratch` and a `COPY --from` of the build
- the check: a run whose changes make a version of the package (the release's rule, from the commit types) builds the
  artifact with that version, after `scripts/check.sh` passes, and keeps it in `<bare>/crate/artifacts/kept`. A build
  that fails refuses the change. A run that makes no version builds nothing
- the artifact: `<publish>:<version>`, artifact type `application/vnd.<name>.v1`, one layer `<name>.tar.gz`
  (`application/vnd.oci.image.layer.v1.tar+gzip`) with each file the same bytes for the same build (sorted names, owner
  0, time 0, mode 0644, or 0755 for one that runs), its source the repo on GitHub, its revision the commit, its created
  time the commit's
- the publish: the release that tags the version starts it, from a process of its own (`crate artifacts <bare>`), also
  started by the worker's start and `crate apply`: the kept build, else one from the tag, pushed by the push login
  ([The ship](#the-ship)). It prints and records the pin line, `<name> <version> <publish> sha256:<manifest digest>`,
  and says `published` ([Events](#events)). Its state is in `<bare>/crate/artifacts`: `published`, each
  `<publish>:<version>` pushed, one a line; `run.log`, the runs' output

## The npm ship

`ship = "npm"`: each version of a package goes to npm as the tarball its check packed, so what npm serves is the tree
crate checked. Nothing on GitHub checks out, installs, builds or checks it again.

- the pack: a check whose run makes a version of a package (the release's rule, from the commit types) packs it, after
  `scripts/check.sh` passes, in the tools member that ran it: `npm pkg set version=<version>`, then `npm pack`, in the
  package's folder. `npm pack` runs the package's own `prepack`, so a package whose files are built (`dist/`) builds
  them there, whatever sets the check ran. The tarball is kept in `<bare>/crate/npm/kept/<commit>-<tag>/`. A pack
  that fails refuses the change. A run that makes no version packs nothing
- the attach: the release that tags the version starts it, from a process of its own (`crate npm <bare>`), also
  started by the worker's start and `crate apply`. Once the tag is on GitHub, the kept tarball goes on the tag's
  GitHub release: made a draft, the file put on it, then published, so the workflow starts with the file there. A try
  that stopped half way is taken up by the next start. It logs in as crate's GitHub App ([The merge
  queue](#the-merge-queue)). A version with no kept tarball (tagged before crate packed it, or a machine that lost
  it) gets no release, recorded: it is published by hand. Its state is in `<bare>/crate/npm`: `released`, each tag
  handled, one a line; `run.log`, the runs' output
- the publish: the repo's own workflow, on `release: published`, publishes that file by npm's trusted publishing
  (OIDC, no token), with provenance. npmjs.com's Trusted Publisher for the package names the repo and the workflow's
  file. The workflows rule ([The merge queue](#the-merge-queue)) allows this shape alone: no reusable workflow, no
  shell of its own, and each step either `actions/setup-node` (Node 24 or later, whose npm does trusted publishing) or
  a run whose each command, one a line, is `gh release download` of the release's files (not `--archive`, the source)
  or `npm publish` of a `.tgz`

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

crate says on its server what it did, so the step that follows need not wait for its timer: a file under
`$XDG_RUNTIME_DIR/crate/events` (`/run/user/<uid>` when unset) gets a line, `<repo> <commit> <time>`, each time it
happens, and a systemd path unit that watches it starts what follows. Nothing waits on an event, and none is needed:
each watcher's timer still runs.

- `published`: an image or an artifact went to its registry, an app's or a declared one's, so an update bot can
  propose it. An app's line is `<repo> <app> <tag> <commit>`, one for each app
- `mirrored-<repo>`: the repo's main went to its GitHub copy, so a node that pulls it can sync
- the folder: `$CRATE_EVENTS` when set, so a test's runs reach no watcher

## The record

crate's record of what it did and how long each part took: one JSON line per step of a run, appended as the step
ends, and a total line when the run ends. A run is one thing crate does: a check, a change's land through the queue,
a postsubmit, an `up`, a copy to GitHub (mirror), a release (a version, an app's publish, or an npm version's GitHub
release), a push of dev images (cache), a declared image's publish (image), a declared artifact's publish (artifact)
or a commit status (status).

A line is the drivetrain's `change_event`, version 1, and nothing else: the record has one vocabulary, with no mapping
layer between crate's lines and what Loki holds. crate is the one source of the contract: a JSON Schema,
`internal/record/change-event.schema.json`, embedded in the binary (`record.Schema`), and no other repo keeps a copy.
Its `source` names every emitter of the drivetrain (`crate`, `monkeydo`, `renovate`, `bootc`, `registry`); crate emits `crate`. `registry` is a watcher of the registry (in dazoo), which writes the published line of each image GitHub builds, with its `layer` `registry` and, in `observed_at`, when it saw the image; its totals need no `failed_check`, `reason` or `log_ref`, which crate, monkeydo and bootc totals do. The
Go type is `record.Line`, the emitter's side of it, and a test checks each kind of line crate writes against it. The
format is a public interface: a change to it is a breaking change, a major version of crate.

- the contract, for everyone else
  - the install: a release holds it at `share/change-event.schema.json`, so
    `/usr/local/lib/crate/current/share/change-event.schema.json` is the current release's
  - a check and a workspace: crate mounts it read-only into every tools member at `/run/crate/change-event.schema.json`,
    and `CRATE_CHANGE_EVENT_SCHEMA` names that path. A repo's tests that emit or read the record validate against it
    there. The file is the binary's own bytes (`$XDG_STATE_HOME/crate/change-event.schema.json`, written when they
    differ), so a check always reads the contract of the crate that runs it. A tools member made before this was
    mounted gets it when it is made again (`crate down`, `crate up`)
- the files
  - the queue: `<bare>/crate/log.jsonl`, each check, land, postsubmit, mirror, release, cache, intake and status of that repo
  - a person: `$XDG_STATE_HOME/crate/log.jsonl` (`~/.local/state` when unset), each `up` of that user. These lines are
    NOT change_events: they are written to the person's own file only, never to the journal or Loki, and their layers
    (`work`, `attempt`) are not in the contract. They share the field names so one reader reads both; nothing validates
    them against the schema and nothing ships them
- the journal: on the server, each line of the queue's record is also one journal entry, `SYSLOG_IDENTIFIER=crate`,
  the JSON line its message, so the node's log shipper carries it (Loki: `{source="crate"}`). A person's record stays
  in its file. `CRATE_JOURNAL=off` keeps a server verb's record out of it: the shell suites and the Go tests set it, as
  their repos are not the server's. For the same reason they set `CRATE_EVENTS`, a folder of their own for the events
  ([Events](#events))
- the queue line: `crate apply` prints `crate: queue repo=<repo> depth=<changes> oldest=<seconds> worker=<what>` for
  each repo whose queue holds a change, so a queue that stops moving shows as a wait that grows in the server's log.
  `worker` is what apply did for it: `started`, `running` (one runs), `paused` (the machine is paused) or `error` (it
  could not tell, with the error on its own line); never nothing
- the line: `schema_version` (1), `ts` (when the step ended, UTC), `source` (`crate`), `event`, `layer`, `run` (its id),
  `step`, `verdict` and `duration_s` always; `repo`, `system` and `commit` (the full sha the layer judged) when the run
  has them; and, where they apply, `landed`, `changes`, `app`, `version`, `ref`, `branch`, `failed_check`, `reason` and
  `log_ref`. There is no free-text note: what a note held is a field of its own
  - the event, from the layer: `intake` is `proposed`; `check`, `land` and `postsubmit` are `landed`; `release`,
    `artifact` and `image` (a declared image's publish) are `published`; `mirror`, `cache` and `status` are
    `operation`, crate's own work and no hop of a change
  - `verdict`: `pass`, `fail` (the change is wrong) or `error` (crate could not judge it: its machine failed, or it
    stopped the run itself); see "whose fault" for how crate decides
  - `commit`: for an `intake` and a `land`, the pushed sha; for a `check`, the candidate main's sha, and `changes` the
    pushed shas it holds; for a `postsubmit`, a `release` and the publishes, main's sha. A land that passed has
    `landed`, main's sha its commit became
  - `app`, `version`, `ref` on a release or an artifact: the app, its tag, and the published artifact with its digest
    (`<publish>-quadlets@sha256:...` for an app, so the pin line `<app> <tag> <artifact> <digest>` is these three).
    `app` is also on a `build` and an `app` step: the app's name. `branch` is the update bot's branch of an `intake`
    or a `status`
  - `version` is as a pin names it, never with a tag's `v`: `0.9.24`, not `v0.9.24`. The record takes the `v` off
    (`record.PinVersion`) and the contract refuses it, so a release line, an artifact line and a node's pin join by
    the same string
  - `observed_at`: when the emitter saw the event, where that differs from `ts`; crate's own lines have none
- a fail or an error total line says three more things: `failed_check`, `reason` and `log_ref`
  - `failed_check`: the step that failed. A check's own `test:<script>` step (a `crate-step:` line, below) when one
    failed, else the crate step (`setup`, `check`, `push`, `attach`, ...); a run with no step that failed names its
    layer
  - `reason`: one line, at most 500 characters, of what broke and what to do. For a check or postsubmit, the first
    failure its output marks, with its message and "(and N more)": a Go test's `--- FAIL: <Test>` with its indented
    lines (a nested subtest too), a `panic:`, a TAP or bats `not ok` with its `#` lines, an `error:` line, a compiler's
    `file:line:` error, or a package's `FAIL`; when no line marks a failure, the last meaningful lines of the
    failing step's output (never a stack trace); a failing `test:` step's reason
    is the lines it printed before its `crate-step:` line. A postsubmit's also says what became of it: the revert
  - `log_ref`: `<node>:<absolute path>` of a file that holds that run's output and no other run's, under the logs' root,
    `/var/log/crate/<repo>/`: for a check, postsubmit, mirror, release and the rest, `<layer>-<run id>.log`, made for
    each run; for a land, the change's own log, `land-<sha>.log`, which is its output from entering the queue to its
    verdict. A failed run that printed nothing still has its file, holding its reason. On a machine with no logs' root
    (below) the path names a file that was never made
  - the logs' folder: dazoo makes `/var/log/crate` (crate's account, group `crate-logs`, mode 2750, setgid), so each
    folder and file crate makes under it has that group, and the agents on the node's other account read a failed run's
    log. crate makes `<repo>/` and each log (0640) in place, so they have the group of the setgid root, and it never
    changes a group or setgid: chmod(2) takes setgid off a folder when the caller is not in the folder's group, which
    crate's workers are not until their user manager restarts, so a mend never asks for it. `crate apply` mends the
    modes, and a log with another group (made outside the folder) is copied into a new file made in place and renamed
    over it, once it has been quiet for a minute. It never makes the root, and never writes a log into its account's home. A machine without the root is not as dazoo declares: a check or
    postsubmit there records an `error` (`failed_check` `logs`, the reason names the folder and dazoo's declaration), its
    changes wait and are checked again, and a push that would enter the queue is refused with the same reason.
    `CRATE_LOGS` moves the root, for a test
  - no run's output holds a value crate holds as a secret (the GitHub App's key, its installation tokens, the push
    login) or a Secret it mounts into a check, a postsubmit or a workspace (an app's `dev.yaml`): the file is written
    through a mask (`internal/secrets`) that replaces each with `***`. What a repo's own check prints is the repo's:
    crate masks only the values it knows
  - the files are kept 30 days (`gate.OutputKeep`, as long as Loki keeps the line that names them); `crate apply`
    removes the older ones. The old place, `<bare>/crate/output/`, holds what was made before the logs had their own
    root: it is not written now, and the sweep takes its files out as they age, until it is empty. A change that
    entered the queue before keeps its log, `<bare>/crate/queue/<sha>.log`, where it began
- the steps, in order; a step that does not run writes no line
  - `wait`: a change's time in the queue before a run took it (a land)
  - `image`: the dev image on this machine
  - `hold`: the wait for a slot on the machine
  - `services`, `setup` before `tools` in a check and postsubmit; else `tools`, `setup` (a new tools member only)
  - `build`: an app's built image (a check and postsubmit), one line for each app
  - `app`: an app started until healthy, one line for each app
  - `check`: `scripts/check.sh`
  - `test:<script>`: a step the check reports itself, by printing `crate-step: <name> <seconds> <pass|fail|error>` on
    its stdout: each such line is a line of the run's record, with that name, so `just validate` shows each script's
    time and verdict. It is in the record and the journal, and not in the summary
  - `pack`: a package packed with its version, in a check of a repo with `ship = "npm"`
  - `revert`: postsubmit's revert of a red main
  - `push`, `run files`: an app's image, and its run files beside it (a release of an app with `publish`); a dev
    image the cache pushed by its hash
  - `point`: the cache's push of the green main's dev image as `:main`
  - `held`: the cache's ask of this machine's store for the dev images it holds (by the ledger); a line only when it
    errs
  - `attach`: an npm version's tarball put on its tag's GitHub release, which is then published
  - `total`: the run, its verdict the run's; a land's runs from entering the queue to its verdict
- the summary: one line at the end of a run, in its output (the push, postsubmit's log, `up`'s stderr):
  `crate: hold 0s, image 2s, tools 1s, setup 61s, build 140s (shop), app 5s (shop), check 30s; total 242s, pass`
- a run with no total line was stopped. A line crate cannot write is dropped: the record never fails a run

```sh
# the median of each step of a repo's checks
duckdb -c "select step, median(duration_s) from '<bare>/crate/log.jsonl' where layer = 'check' group by step"
# the last ten lands: commit, verdict, seconds from entering the queue to the verdict
jq -r 'select(.layer == "land" and .step == "total") | [.commit[:12], .verdict, .duration_s] | @tsv' <bare>/crate/log.jsonl | tail
# in Loki: what failed, and where its output is
{source="crate"} | json | schema_version="1" | step="total" | verdict!="pass"
```

## Changing crate

crate is never landed through crate: it is the queue, so a broken change would block its own fix. A change goes
straight to GitHub's `main` once `just check` passes (vet, tests, shellcheck, and the queue's tests on real git and
podman).

- `just release <major.minor.patch>`: tag the version, move the major tag, and publish `crate-linux-amd64.tar.gz` to
  the GitHub release and to `ghcr.io/matta-kelly/crate:<version>`. Needs `gh` logged in, and the push login
  (`~/.config/crate/push-auth.json`, a token with `write:packages`). The release writes crate's own published line
  to the record (layer `release`, app `crate`, its version, the artifact with its digest, the commit), so crate's own
  chain is whole; `CRATE_JOURNAL=off` keeps it out of the journal, as a test does
- `just rollback <major.minor.patch>`: move the major tag back
- test sets: the system tests (`internal/system`) make sets of podman objects named `cratetest-<pid>-<n>...` and
  slices `crate-test-<pid>...`; their `<pid>` is the run's owner. A run removes its own sets on every way out (the end
  of the tests, TERM, INT, HUP, and just before the go test timeout), and begins by removing the sets of owners that
  are dead. An owner is dead when its pid has no process, or its process started at another time than the run's marker
  says (a volume `cratetest-<pid>-owner` with the label `crate.test.owner=<pid>:<start time>`, so a reused pid is
  never taken for the owner). A set with no marker is judged by its objects: live only when its pid is alive and the
  object is newer than that process; an object of unknown age is live, so the sweep never removes what it cannot tell.
  Each test world has a dev image of its own (`localhost/crate-test/<world>`), and its parts are matched by its name
  and a dash, so one world never removes another's. The package runs 8 tests at once, whatever the machine's CPUs
- limits: every outside call has one (`internal/limit`); `CRATE_LIMIT_SCALE` shrinks them for tests
- processes: every call runs in its own process group (`internal/process`), so a stopped call leaves nothing behind
