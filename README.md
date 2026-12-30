# pvecli — a Proxmox VE CLI, built to learn the API

`pvecli` is a remote command-line client for **Proxmox VE**, written in Go. It
drives a homelab node through the `/api2/json` REST API — inventory, VM and LXC
lifecycle, tasks, storage, ACLs, backups — and bridges that API to a
Terraform / Ansible pipeline.

It is **not** a clone of `pvesh`. `pvesh` only exists *on* the node, behind SSH.
`pvecli` is a remote, typed, scriptable client with the guardrails the web UI
does not offer: `--dry-run` everywhere, JSON output, real task polling, generated
Ansible inventories.

> **Status: M0 → M10 and M12 are closed. M11 and M13 are open on a proof, not
> on code.** `pvecli` reads a
> node's whole inventory, creates, configures, clones, snapshots, starts and
> destroys both virtual machines and LXC containers, explains a `403` instead of
> suggesting you escalate, has been used to destroy a running VM and bring its
> service back, drives a full Terraform → inventory → Ansible chain whose drift
> it measures, reads the network configuration and applies it, groups resources
> into pools, feeds storages by URL or by upload, and moves a guest between
> nodes — over verified TLS, with a non-root token. It ships as a static binary
> for macOS and Linux, completes VMIDs at the `Tab` key, and runs from the node
> itself.
>
> Since M9 it also **declares** a VM and the services that go in it — one
> command, no HCL to write — and ends the run by saying how to get in. Since M10
> it drives Cloudflare Tunnel, so a service reaches the web without a single
> port opened on the router. Since M12 it mints its **own** first token from a
> password, so the bootstrap no longer needs SSH, and finds the token secret in
> one of three sources instead of one. M13 reaches **inside** a guest without
> SSH — the QEMU agent for a VM, the console for a container, which has no exec
> endpoint at all — filters guests through the PVE firewall, manages scheduled
> backup jobs, and mints the **custom role** those jobs need, so granting one
> privilege no longer means handing over the whole node. Since then it also
> declares storage backends, carries a `caddy` role in its catalogue, and
> reboots the node itself — proving it came back by an uptime that *fell*.

```sh
pvecli iac scaffold
pvecli vm declare app-01 --vmid 220 --cores 2 --memory 8192 \
    --ip 192.168.1.220/24 --gateway 192.168.1.1 \
    --with docker,postgresql
pvecli iac plan && pvecli iac apply
pvecli iac configure --playbook pvecli.yml --idempotence
```

```
accès aux services installés :
HÔTE    ACCÈS                 VALEUR
app-01  ip                    192.168.1.220
app-01  ssh                   ssh ops@192.168.1.220
app-01  docker                29.7.1
app-01  postgresql.host       192.168.1.220:5432
app-01  postgresql.database   app
app-01  postgresql.user       app
app-01  postgresql.password   → trousseau : security find-generic-password …
```

Growing it later is one flag, because a declared VM is **data**, not code:

```sh
pvecli vm declare app-01 --memory 16384 --disk 25 && pvecli iac apply
```

`--with` reaches into a service catalogue (`internal/catalog/assets/catalog.yaml`,
plus one Ansible role per entry), and one of those services is `caddy`: a
**shared** reverse proxy, not a per-project one. Its Caddyfile is generated and
deliberately route-free — each project drops its own fragment in
`/etc/caddy/conf.d/`, written by its own deploy, and Caddy imports whatever is
there. That fragment is validated *before* it is reloaded, and the proxy is
reloaded rather than restarted: one project shipping a bad route must not drop
the connections of every other project sharing the same Caddy. It publishes no
port in the catalogue, on purpose — Cloudflare terminates the public TLS, and
this Caddy only ever sees loopback traffic from `cloudflared`.

## Why this exists

This is a learning project with a product's discipline. The goal is to
understand Proxmox VE by building the tool that talks to it, endpoint by
endpoint, rather than by clicking through the web interface.

Two rules make it work:

1. **No endpoint written from memory.** Every path is checked against the
   official PVE 9.x API viewer before it is implemented, and recorded with its
   source in [`docs/API-MAP.md`](docs/API-MAP.md).
2. **No milestone without proof.** Each batch of stories closes on a command
   that must actually run against a real node — not on a passing test suite.

Every lesson learned, including the mistakes, goes into
[`docs/LEARNING-LOG.md`](docs/LEARNING-LOG.md).

## The write contract

Every mutation goes through one pipeline. A write that does not is a bug, not a
variant:

```
1. PRE-READ    does the target exist? is it locked?
2. PLAN        the RESOLVED payload on stderr — not a paraphrase
3. GATE        --dry-run stops here; otherwise confirm
               (destructive: retype the target id, not "y")
4. WRITE
5. POLL        HTTP 200 is an acceptance, not a success. Wait for exitstatus.
6. LOG         on failure: last 20 lines of the task log, exit code 4
7. POST-READ   independent proof — and it is THIS that gets printed
```

Steps 5 and 6 are skipped for a synchronous mutation. Step 7 never is: a test
fails if it is.

## Design principles

- **`HTTP 200` is not success.** Proxmox mutations return a UPID — a task id. A
  command that does not poll the task to its `exitstatus` and then re-read the
  resource is considered non-compliant.
- **Verified TLS, not `--insecure`.** Self-signed lab certificates are handled
  by SHA-256 fingerprint pinning; a node reached by LAN address but holding a
  certificate issued for a routable name (Tailscale, ACME) is verified against
  that name with `tls.server_name`. `--insecure` exists, works, and complains
  loudly on stderr every single time. The bpg/proxmox Terraform provider knows
  neither a server name nor a pinned fingerprint, so `pvecli iac plan|apply`
  then opens a TLS listener on 127.0.0.1 for the duration of the run, verifies
  the node itself and relays Terraform through it (`-var proxmox_endpoint`,
  `SSL_CERT_FILE` on an ephemeral certificate) — never `insecure = true`.
- **Least privilege.** A dedicated, expiring API token with `privsep=1` and the
  narrowest role that does the job. `root@pam` is never used.
- **Secrets never touch disk.** The token secret lives in the OS keychain and
  reaches the process through the environment. It is redacted from every trace,
  and a test scans the whole `--verbose` output to prove it.
- **stdout is data.** Progress, warnings and prompts go to stderr, so
  `pvecli vm ls -o json | jq` always works.
- **`cmd/` never speaks HTTP.** Commands call services, services call the API
  client, everything is behind interfaces — the test suite runs with no Proxmox
  node powered on.

## Install

```sh
curl -fsSL https://raw.githubusercontent.com/dev-toolings/pvecli/main/install.sh | sh
```

It detects the platform, resolves the latest release, **verifies the SHA-256
before installing**, moves the binary into `~/.local/bin` and installs the
[AI agent](#ai-agent). A checksum that does not match aborts the install and
leaves nothing behind. An installer piped into a shell runs code that arrived
over the network, and the least it owes you is proof that the byte on your disk
is the byte that was published.

On a terminal, when no configuration file exists yet (`$PVECLI_CONFIG`,
otherwise `$XDG_CONFIG_HOME/pvecli/config.yaml`, otherwise
`~/.config/pvecli/config.yaml`), the script then offers the first
configuration: API address, node name, TLS (pin the certificate, or set
`tls.server_name` when that name is not the address), then either an existing
token or `pvecli login`, then `pvecli doctor`. Questions are read from
`/dev/tty`, because `curl | sh` has already consumed standard input. An
existing file is left untouched. `PVECLI_NO_SETUP=1` skips the offer and
prints the commands. A run with `PVECLI_ONLY_IF_NEWER=1` (the daily timer)
never asks.

| Variable | Effect |
| --- | --- |
| `PVECLI_VERSION` | pin a version instead of the latest |
| `PREFIX` | install root (default `~/.local` → `~/.local/bin`) |
| `PVECLI_NO_AGENT=1` | skip the Claude Code agent |
| `PVECLI_NO_SETUP=1` | install only: do not offer the first configuration |
| `PVECLI_ONLY_IF_NEWER=1` | do nothing if that version is already installed; never offer setup |

### Staying up to date

The shortest path is the binary itself:

```sh
pvecli upgrade             # ou : pvecli --upgrade
pvecli upgrade --dry-run   # dit ce qu'il téléchargerait et où, sans rien écrire
pvecli upgrade --force     # depuis un build « dev », ou pour réinstaller à version égale
```

It applies the same rule as `install.sh`: the published `SHA256SUMS` is checked
against the bytes received **before** anything touches the disk, and the
replacement is a rename within the destination directory — an interrupted
download leaves the working binary in place, never a half-written one.

It refuses two things by default, both liftable with `--force`: overwriting a
locally built (`dev`) binary, which almost always contains *more* than the
latest release, and reinstalling a version already on disk.

Three ways to keep a fleet current, from most to least automatic. The timer
below installs silently; `pvecli upgrade` installs when *you* ask;
`update check` only ever tells you.

`PVECLI_ONLY_IF_NEWER=1` turns the installer into a cheap no-op when the binary
on disk is already the published one — which is what makes it safe to run on a
schedule. The schedule itself is two systemd user units:

```sh
scripts/autoupdate/install-timer.sh              # once a day, from now on
scripts/autoupdate/install-timer.sh --uninstall  # and back out
```

`systemd --user`, not root: pvecli installs into `~/.local/bin`, and there is
nothing here that needs privilege. `Persistent=true`, so an evening spent
powered off doesn't silently skip a day.

It runs the **local copy** of `install.sh` and not `curl … | sh`, deliberately.
A daily pipe from the network grants whoever takes the repository one code
execution per day on your machine; here the script is versioned and reviewed,
updating it stays a deliberate `git pull`, and the bytes it installs are still
proven against the release's `SHA256SUMS`. Reviewed script, proven bytes.

```sh
systemctl --user list-timers pvecli-update.timer   # when it next fires
systemctl --user start pvecli-update.service       # check right now
journalctl --user -u pvecli-update.service -n 20   # what it did
```

### Getting notified, without auto-installing

The timer above *installs* silently. If you'd rather just be *told* a new
release exists — on your own schedule, without a background service touching
your disk — `pvecli update check` covers that instead, and the two coexist:

```sh
pvecli update check           # à jour / vX → vY disponible / dev / vérification impossible
pvecli update check --force   # ignore le cache de 24h, refait l'appel réseau
```

For a heads-up at every new terminal:

```sh
pvecli update install-hook             # wires it into ~/.zshrc / ~/.bashrc
pvecli update install-hook --uninstall # removes it again
pvecli update install-hook --print     # just prints the snippet, writes nothing
```

`install.sh` and `make install` already call this after installing the
binary — a failure there does not fail the install, it only means the
notification stays unwired. `PVECLI_NO_SHELL_HOOK=1` skips it outright.

The snippet makes two separate calls, on purpose — one command cannot both
answer the prompt instantly and be allowed to wait on the network:

- `pvecli update check --notify` runs in the **foreground**: it only ever
  reads the 24h cache (`$XDG_CACHE_HOME/pvecli/update-check.json`), never the
  network, so it can never block the prompt. Silent unless an update is
  already known, and silent for a locally-built (`dev`) binary.
- `pvecli update check --refresh` runs **detached in the background**: it is
  the one allowed to reach GitHub (2s timeout), and it never prints anything,
  success or failure — it only updates the cache for the *next* terminal.

The same snippet runs `pvecli node updates --notify` / `--refresh` for the
default node, with a 6h cache keyed by context and node: one line when the node
has pending updates or waits for a reboot, nothing otherwise. Re-run
`pvecli update install-hook` once to pick it up on a poste wired before.

The trade-off is deliberate: the notification is always one terminal behind
the truth. See `cmd/assets/update-notify.sh` for why the backgrounding
itself is written the way it is (avoiding zsh's own job-control noise).

Only `linux/amd64` and `darwin/arm64` are published. Anywhere else, build from
source — Go 1.26+:

```sh
git clone https://github.com/dev-toolings/pvecli.git
cd pvecli
make build          # → ./pvecli, version and commit injected at link time
make install        # → ~/.local/bin/pvecli, AND the agent in ~/.claude/agents/
```

`make install` deliberately does two things. The binary lands in `PREFIX`
(`~/.local` by default — `/usr/local` needs `sudo`, and an install target that
asks for root to place a user binary is a target people run under `sudo` without
thinking). The second is the Proxmox subagent.

Onto the node itself:

```sh
make release VERSION=v0.1.0          # dist/… + SHA256SUMS
make install-node VERSION=v0.1.0     # scp, then `pvecli --version` there
```

`install-node` copies to a `.new` path and moves it into place, so a binary
being replaced while it runs is not a half-written file. The node it targets is
`NODE=192.0.2.23` by default; override it. The node never receives the agent:
a hypervisor does not run Claude Code.

### Releasing

The CD half is driven from the Actions tab — **Release → Run workflow** — with
one choice:

| Ampleur | Bumps | `v1.4.9` becomes |
| --- | --- | --- |
| `low` | patch — a fix | `v1.4.10` |
| `mid` | minor — a compatible addition | `v1.5.0` |
| `high` | major — a break | `v2.0.0` |

The workflow reads the latest tag, computes the next version, creates and pushes
the tag, then publishes. `dry_run` builds and verifies everything without
tagging or publishing. Pushing a `vX.Y.Z` tag by hand takes the same path,
minus the computation.

Nothing is published that has not been proved, in this order:

1. `verify` **reuses `ci.yml`** rather than copying its steps — two lists that
   must stay identical always drift, and it is the copy that silently loses a
   check;
2. each binary is **executed on its own platform** (an Ubuntu runner and a macOS
   runner), not merely compiled. `-ldflags` that fail to apply produce a
   perfectly valid binary that answers `dev`, and nothing flags it at build
   time;
3. the checksums are re-confronted with their files;
4. GitHub attests the provenance, because a SHA-256 proves a file has not moved
   and says nothing about where it came from.

```sh
gh attestation verify pvecli_v0.1.0_linux_amd64 --repo dev-toolings/pvecli
```

### First run

On a Linux workstation with user-scoped `systemd-creds`, one command prepares a
Proxmox host after installing Proxmox VE:

```sh
pvecli node setup --endpoint https://pve.example:8006 --no-subscription
```

Verify the displayed certificate fingerprint against the Proxmox console and
provide the administrator password at the hidden prompt. Setup detects a
standalone node, creates a dedicated API token with privilege separation and
stores it encrypted for the local user. The token can manage APT on the
selected node and read its storage inventory. Reboot permissions are granted
only when requested. Setup configures the public repositories
when requested, refreshes APT and reports storage and package status. Use
`--context <name>` to add a host alongside existing contexts, or `--node <name>`
to select a node in a cluster.

`--dry-run` previews the setup without creating local configuration or remote
credentials. For unattended setup, provide the verified SHA-256 fingerprint
with `--fingerprint`, the password through `PVE_PASSWORD` and `--yes` for
confirmation. Omit `--no-subscription` to keep the configured repositories.
Add `--setup-ssh` in a terminal to create or reuse an Ed25519 key dedicated to
this workstation and SSH destination. OpenSSH may ask for the host key to be
confirmed and for an existing password or key to authorize the new public key.
The private key stays on the workstation. Setup checks the remote node name
before adding the key, then verifies authentication with that specific key
before running APT. Subsequent SSH commands in pvecli reuse it for the same
destination. A Proxmox cluster may share root's authorized keys across nodes.

Add `--upgrade` to install available packages via SSH and set `--ssh-host` if
SSH reaches the selected node at another address.
Add `--reboot` to reboot when a newer kernel requires it and verify that the
node returns. A completed setup is detected on the next run with the same
options. An existing API token is reused and must already have the necessary
privileges.

#### Manual API setup

You need an API token. `root@pam` works and is exactly what this tool is built
to avoid — create a dedicated one instead. `pvecli login` does it for you: it
trades a password for a ticket (`POST /access/ticket`, the same call the web UI
makes), and uses that ticket to create the user, the token and its ACL.

The GitHub installer walks through this sequence on a terminal when no
configuration file exists yet. The commands below are the same path, by hand.

```sh
pvecli config init --endpoint https://pve.example:8006 --node pve
pvecli config trust     # pin the certificate. Stronger than --insecure, costs one command
# when the certificate name is not the address (Tailscale, ACME), instead of trust:
# pvecli config set tls.server_name pve.example.ts.net
pvecli login --user root@pam
# → the token secret is printed ONCE. PVE does not store it in clear and will
#   never show it again.
```

The password is only ever typed at the prompt, without echo (`PVE_PASSWORD` in a
script). `login` is replayable: an existing user and ACL are reapplied quietly,
an existing token is left alone — and cannot hand back its secret a second time.

<details>
<summary>Without a PVE password — the same thing by hand, on the node</summary>

```sh
pveum user add automation@pve
pveum acl modify / --roles PVEAuditor --users automation@pve
pveum user token add automation@pve pvecli --privsep 1
# → note the secret. It is shown ONCE and never again.
```

</details>

The secret never goes in a file and never goes in a flag — `ps` and the shell
history both read flags, which is why there is no `--token-secret`. Three
sources are tried, first one to answer wins. Pick **one** — these are
alternatives, not steps:

```sh
export PVE_API_TOKEN_SECRET='<the secret>'          # 1. environment
pvecli config set secret_command 'pass show pve/token'  # 2. a command whose stdout IS the secret
pvecli auth set-secret                              # 3. the OS keyring, prompted without echo
pvecli auth status                                  # which source answered, never the value
```

`auth status` says **ABSENT** when the secret is not *reachable* — not when it
does not exist. It cannot know the second question. If it says that while you
are sure the secret is on disk somewhere, the missing piece is usually the
wiring, not the secret: point source 2 at the file.

Then:

```sh
pvecli doctor           # network → TLS → auth → node → privileges, in that order
pvecli vm ls            # the first real answer
```

`doctor` is the command to run when anything is wrong. It walks the chain in
order and stops at the first broken link, so the answer is which layer failed,
not that "it does not work".

### Shell completion

```sh
pvecli completion zsh > "${fpath[1]}/_pvecli" && exec zsh
pvecli vm show <Tab>        # → the existing VMIDs, with their names
```

The completion is dynamic: it reads `GET /cluster/resources` to offer VMIDs,
nodes, storages, pools and tags. The answer is cached for ten seconds so
hammering `Tab` does not hammer the API, and if the node is unreachable it says
nothing at all rather than printing an error into the prompt.
`pvecli completion --help` covers bash, fish and powershell.

### AI agent

`make install` also writes a Claude Code subagent into the user's **global**
configuration:

```sh
pvecli ai install          # → ~/.claude/agents/proxmox-ops.md
pvecli ai status           # absent | à jour | diffère
pvecli ai print            # the definition, to stdout, writing nothing
```

The definition is `go:embed`-ed into the binary, so it travels with the CLI it
describes and `ai install` fetches nothing. An agent documenting flags the local
binary does not have is worse than no agent at all.

What it carries is what `--help` cannot: *an acceptance is not a result*, the
`managed` ownership guard, the deliberate refusals (`Sys.Modify`,
`Permissions.Modify` — reported, never worked around), the reserved 900-999
range, the destructive-action protocol, and the traps that actually cost time
here — `8192` and not `8`, the missing guest agent that turns an 18-second apply
into twelve minutes, Debian's default vhost answering `200 OK` with its own
page.

```
> crée-moi une VM 4 vCPU 16 Go nommée api-01
  ▸ proxmox-ops: doctor → main.tf → iac plan → iac apply → iac configure
```

Install refuses to overwrite a file that differs from the embedded one: the
difference is either a customisation or an older version, and both are worth
reading before losing. `--force` settles it. `make uninstall` removes the binary
and leaves the agent, for the same reason.

The node itself never receives the agent — `make install-node` is a different
target, and a hypervisor does not run Claude Code.

## Usage

```sh
pvecli --version    # version of this binary
pvecli version      # version of the Proxmox node (GET /version)

pvecli config init --endpoint https://pve.example:8006 --node pve
pvecli config trust                     # pin the node's certificate fingerprint
pvecli config show                      # effective config, and where each value came from
pvecli doctor                           # network → TLS → auth → node → privileges

pvecli node ls
pvecli vm ls -o json | jq '.[].name'
pvecli vm show 211
pvecli vm mem 211                       # ce que l'invité appelle disponible, pas ce que le ballon compte
pvecli storage content local --content iso
pvecli task ls --running
pvecli task ls --all --errors --since 24h
pvecli task ls --all --vmid 211
pvecli task log '<UPID>' --follow --tail 20
```

The task table shows the node and the full UPID. `task show`, `task log` and
`task wait` use the node embedded in that ID. `task log --follow` writes log
lines to stdout, reports the final result on stderr and exits with code 4 if
the task fails. The VMID filter matches the task's target. For a backup job
covering multiple guests, search without the VMID filter and consult its log.

`vm mem` mérite un mot, parce qu'il répond à une question que le reste ne
répond pas. Proxmox dérive la mémoire d'une VM de virtio-balloon, `total_mem`
moins `free_mem`, donc le cache de pages y compte comme occupé et un hôte à
conteneurs au repos affiche 90 % sans manquer de rien. `vm mem` lit
`MemAvailable` dans l'invité par l'agent et pose les deux lectures côte à côte,
avec le cache récupérable et le PSI qui tranche.

Le nœud lui-même peut afficher le bon chiffre : `scripts/pve-availmem-patch`
ajoute `availmem`, `cachemem` et `memused` à l'API et branche la jauge du résumé
dessus. C'est un patch de fichiers appartenant à `dpkg`, donc réappliqué par un
hook APT après chaque mise à jour, avec `revert` pour revenir en arrière.

Creating a virtual machine, guardrails included:

```sh
# See the resolved payload. Nothing is sent.
pvecli vm create 211 --name lab-app-01 --cores 2 --memory 2048 \
    --import-from 'local:import/debian-13-genericcloud-amd64.qcow2' \
    --cloud-init --ci-user debian --ssh-keys ~/.ssh/id_ed25519.pub \
    --ip dhcp --dry-run

# Same command without --dry-run: confirms, writes, follows the task to its
# exitstatus, then re-reads the guest and prints THAT.
pvecli vm start 211
pvecli vm shutdown 211
```

Those first two lines are not redundant. `--version` answers offline, with no
token and no network. `version` needs the network, a verified TLS chain and a
valid token. Two commands that fail for entirely different reasons should not
share a name — most CLIs get this wrong.

Containers, unprivileged unless you insist otherwise:

```sh
pvecli storage content local --content vztmpl
pvecli lxc create 120 --hostname web \
    --ostemplate local:vztmpl/debian-13-standard_13.6-1_amd64.tar.zst \
    --rootfs local-lvm:8 --net vmbr0 --ip 192.0.2.120/24 \
    --ssh-keys ~/.ssh/id_ed25519.pub --dry-run
```

`unprivileged=1` is in that payload without being asked for. Root inside the
container is uid 100000 on the host; in a privileged one it is root on the host,
and the container boundary becomes the only thing between the two.

The root password is never a command-line argument — `ps` and the shell history
both read those. It comes from `--password-stdin` or `PVECLI_CT_PASSWORD`.

Destruction answers to whoever owns the resource:

```sh
$ pvecli vm rm 212
Error: le guest 212 porte le tag « managed » : il appartient à Terraform, pas à toi.
  détruis-le par son propriétaire :  terraform destroy -target=…
  sinon le state décrira une ressource qui n'existe plus.
```

That check runs in the pre-read, before a single write leaves the process.
`--force-unmanaged` lifts it, and says in the same breath that it should not be
used: an operator who cannot override a guard works around the tool instead.

A backup is only worth what a restoration proves:

```sh
pvecli backup run 212 --storage local --mode snapshot --compress zstd
pvecli backup ls --check      # ← the guests with NO backup. RPO: infinite
pvecli backup restore local:backup/vzdump-qemu-212-….vma.zst --newid 910
```

`--check` is the useful half: a listing shows what exists, and the thing worth
knowing is what does not. `run` never prunes unless asked — the API's own
default deletes older archives — and its proof is the new archive appearing on
the storage, not the task's `exitstatus`. `restore` never overwrites a live
guest, because restoring over the original destroys the thing the backup was
meant to protect before anyone has checked the archive is any good.

But an on-demand backup only proves someone was there to launch it. The backup
that will actually exist on the day of the failure is the *scheduled* one — and
it is also the only one whose failure is silent:

```sh
pvecli backup job ls                       # ← empty means: RPO infinite, cluster-wide
pvecli backup job create --vmid 220,221 --storage pbs-infra \
    --schedule '02:30' --keep-last 3 --keep-daily 7
pvecli backup job set  vzdump-abc --enabled=false   # suspend, don't delete
pvecli backup job rm   vzdump-abc                   # retype the id to confirm
```

Three guards that are not in the API. `create` **requires** a retention: the
schema's default is `keep-all=1`, so a job left alone writes forever and fills
the storage — causing the very disk failure the backup existed to absorb. `ls`
shows the **next run**, because a schedule the node did not parse looks exactly
like a healthy job in a list of names. And `set` **merges** the retention
instead of replacing it: `prune-backups` is a single value API-side, so sending
only the counter you just changed would erase the others — and the next run
would delete archives nobody asked to delete.

The listing also reads `remove`, the switch that arms the retention. A policy
written but disarmed shows up as `keep-last=3 (INERTE : remove=0)` rather than
as a policy, because the reassuring version of that line is the dangerous one.

### Knowing that a backup failed

A scheduled job is the one that runs when nobody is watching, so it is also the
one whose failure nobody sees. A fresh node ships with a single target,
`mail-to-root`, writing to `root@pam`'s local mailbox: on a lab with no outgoing
MTA, that failure is reported where no one ever looks. The RPO is intact on
paper and the feedback loop is cut.

```sh
pvecli notify target ls                    # ← only the built-in means: nobody is told
pvecli notify webhook create discord --discord "$DISCORD_WEBHOOK"
pvecli notify matcher create discord-alerts --target discord --severity warning,error
pvecli notify target test discord          # the only step that proves delivery
```

Three traps this family walks around, all measured against the lab node on
2026-08-18 rather than inferred.

`--mode all` with several severities produces a rule that can never match. The
node accepts it, the UI renders it normally, and nothing routes: `all` requires
every criterion to hold *at once*, entries of one list included, and a
notification carries exactly one severity. A failing `vzdump` reported
`notified via target mail-to-root` alone until the mode was switched. So the
command switches to `any` by itself past the second severity, and **refuses** an
explicit `--mode all` rather than silently overriding the choice.

A comma-joined list is accepted, then inert. `match-severity` is an array;
sending `warning,error` as one value passes validation and matches nothing ever
after. Only repeated keys leave this CLI.

And a webhook's `url` is validated against a URL regex, so a whole template
(`{{ secrets.url }}`) is rejected by an error that never mentions templates.
`--discord` therefore splits the URL: the stable part stays in the clear, the id
and token go into two secrets the node never renders back.

The body it writes is a Discord **embed**, and deliberately does not carry
`message`. A vzdump report is capped at 1 MiB node-side while an embed caps at
4096 characters, so including it would fail the request with a 400 on exactly
the days a backup went badly wrong. The posted message is ~300 bytes whatever
happens: event title, node, source, severity, and the job id when the run was
scheduled. Full detail stays one tap away in the node's task list. An embed is
also the only Discord primitive that reflows on a phone, since Discord renders
no markdown tables and a code block scrolls sideways on a narrow screen.

One caveat worth stating: `notify target test` posts **straight to the target**
and bypasses matchers. A test that arrives proves the downstream half, never the
routing. Proving the whole chain needs a real event.

Those scheduled jobs need `Sys.Modify` — and among the node's built-in roles,
only `Administrator` carries it. Since an ACL grants a *role* and never a
privilege, the least-privilege way out is a custom role:

```sh
pvecli access role add ops-backup --privs Sys.Audit,Sys.Modify
pvecli access acl set --path / --role ops-backup --token automation@pve!pvectl
pvecli access role set ops-backup --add-priv Datastore.Allocate   # union, computed here
pvecli access role rm  ops-backup                 # lists who loses the rights first
```

`--add-priv`/`--rm-priv` read the role, merge locally and send the **full**
list: the API's `append` would compute the union node-side, so `--dry-run` could
not show the result — and removing a privilege has no API primitive at all.
Losing a privilege is treated as destructive, because every identity holding the
role loses it without any ACL being re-read.

The name cannot start with `PVE`: that namespace is reserved, and the refusal
comes from the node itself — `create_role` rejects `/^PVE/i`, **case
insensitively**. So a custom role can *not* be called `PVEBackupJobAdmin`; call
it `ops-backup`. `Administrator` and `NoAccess` are taken too.

A `403` is an information, not an obstacle:

```sh
$ pvecli lxc start 120                                    # → HTTP 403, exit 3
$ pvecli access whoami --can VM.PowerMgmt --path /vms/120  # → non, exit 1
$ pvecli access acl set --path /vms/120 --role PVEVMAdmin --token …
$ pvecli lxc start 120                                    # → running
```

Four commands, one identity throughout. The fix is a targeted ACL on the one
guest concerned — never a switch to `root@pam`, never `Administrator` on `/`
(which `acl set` refuses outright unless you spell out `--i-know-what-im-doing`).
`whoami --can` answers on stdout and in the exit code, so a script can branch on
it.

The network is the one place where the tool deliberately stops short:

```sh
pvecli net ls pve            # the ATTENTE column marks what a pending change touches
pvecli net apply pve         # retype the node name — this is what can cut the node off
pvecli net revert pve        # the reflex to know BEFORE you need it
```

PVE separates *writing* the network configuration from *applying* it, and that
gap is the whole safety net: until `apply`, nothing has moved and `revert`
throws the draft away. `pvecli` reads, applies and reverts — it does not create
or edit interfaces, because a form that validates what you type is a better
place for that.

The pending diff does not arrive in the API's `data` envelope; it comes back as
a sibling key that a client unwrapping `data` never sees. That is precisely the
thing an operator must see before touching anything.

Storages are fed by the node, not through your laptop:

```sh
pvecli storage download-url local --content iso \
    --url https://…/alpine-virt-3.21.4-x86_64.iso \
    --checksum c72ea5… --checksum-algorithm sha256
pvecli storage upload local ./image.qcow2 --content import   # local file, multipart
pvecli storage rm local local:iso/alpine-virt-3.21.4-x86_64.iso
```

`download-url` opens the connection **from the node**: a 4 GB image travels over
the node's uplink, not yours. The checksum is not decoration — the image you
drop today becomes the template you clone tomorrow, and an alteration in transit
propagates to every clone without ever announcing itself. Omit it and the
command says so; get it wrong and the node deletes what it downloaded.

Declaring **where** the cluster may write is a different family — `storage def`,
in a sub-name, because `storage rm <storage> <volid>` already deletes a
*volume*: a one-argument `storage rm <storage>` would silently delete the whole
storage definition when you forgot the volid.

```sh
pvecli storage def ls                       # warns when no backup target lives off-node
pvecli storage def add nas-backup --type nfs \
    --server 192.168.1.50 --export /export/pve --content backup
export PVE_STORAGE_PASSWORD="…"             # cifs and pbs only
pvecli storage def add pbs-infra --type pbs --server pbs.lan \
    --datastore archives --username archiver@pbs --content backup
pvecli storage def set nas-backup --disable # suspend, reversible
pvecli storage def rm nas-backup            # removes the CONFIG ENTRY, not the data
```

The password never travels as a flag: it comes from `PVE_STORAGE_PASSWORD` or a
masked prompt, because a flag is visible in `ps` to every user of the machine
and stays in the shell history. `rm` deletes the entry in
`/etc/pve/storage.cfg` — the archives on the share stay where they are — but it
first names every scheduled backup job writing there, since such a job then
fails on every run, silently. These writes need `Datastore.Allocate` on
`/storage`, not `Sys.Modify`: the built-in `PVEDatastoreAdmin` role already
carries it.

Rebooting the **node** — the widest blast radius in the CLI, so it asks you to
retype the node's name:

```sh
pvecli node reboot pve            # stops ALL guests; only onboot=1 ones come back
pvecli node reboot pve --wait 15m # how long the node gets to return (default 10m)
pvecli node reboot pve --no-wait  # returns immediately, and proves nothing
```

This is not `vm reboot`. The API returns **no UPID** here — a node cannot report
on a task whose whole point is that it stops answering — so the HTTP 200 is an
acceptance, not a success. The proof is taken from outside, and "the node
answers again" is not it: the node keeps answering for several seconds after
accepting the command, while systemd walks down its units. What `pvecli` waits
for is an **uptime that falls**, since uptime rises monotonically and can only
drop across a boot. Privilege is `Sys.PowerMgmt` on `/nodes/{node}`, not
`Sys.Modify` — a token that can rewrite the node's APT sources still cannot
power-cycle it.

The **"no valid subscription" dialog** the web UI raises on every login:

```sh
pvecli node nag status            # reads the node, changes nothing
pvecli node nag off               # suppresses it, then restarts pveproxy
pvecli node nag off --dry-run     # prints the exact script that would be sent
pvecli node nag on                # puts it back
```

This is the only command in the CLI that does **not** speak to `/api2/json`, and
that is forced, not sloppy: the dialog comes from
`/usr/share/javascript/proxmox-widget-toolkit/proxmoxlib.js`, a file on the
node's disk that no REST endpoint exposes whatever the token carries. So it goes
over your own `ssh` — your `~/.ssh/config`, your agent, your `known_hosts` —
with `BatchMode`, so a node that will not take the key fails immediately instead
of prompting for a password inside a pipeline.

The patch is one textual insertion carrying a marker,
`checked_command: function (orig_cmd) { orig_cmd(); return; /* pvecli:nag-off */`.
`orig_cmd()` is still called, so the command the user actually clicked still
runs. Detection looks for that marker and never for a count: the recipe that
circulates, `grep -c "orig_cmd();"`, returns **2 on a pristine file** — those are
the function's own legitimate calls — and therefore reports "already patched"
about a node that is not.

No `.bak` is left and no APT hook is installed, deliberately. A backup restored
after `apt upgrade` would reinstate a stale widget toolkit, and an APT hook is a
script that silently rewrites package-owned files forever. `nag on` is the exact
inverse of `nag off`, and `apt --reinstall install proxmox-widget-toolkit` is the
escape hatch in every case. The accepted cost: upgrading that package brings the
dialog back, `nag status` says so, `nag off` replays in a second.

Worth stating plainly: this circumvents a licence check. On a homelab it is
inconsequential. In production the Community subscription is the clean path, and
it is what opens the better-tested `pve-enterprise` repository.

**APT repositories**, over the API this time (no SSH). A fresh install ships with
`pve-enterprise` enabled; without a key `apt update` fails on it with a 401, and
the node silently stops receiving Proxmox updates. Proxmox VE is free software
(AGPLv3) and complete without a subscription: `no-subscription` is the public
repository Proxmox publishes for exactly that use.

```sh
pvecli node repo ls                        # every stanza, then: is an enterprise repo still enabled?
pvecli node repo no-subscription --dry-run # the writes, and the exact pvesh command that undoes each
pvecli node repo no-subscription           # add no-subscription first, then disable enterprise
```

Additions come before disabling, so the node is never left without a Proxmox
repository. Ceph follows the same rule **within its release**:
`ceph-squid-enterprise` becomes `ceph-squid-no-subscription`, never Tentacle,
because changing Ceph series is a major upgrade, not a repository change.
Disabled stanzas stay in their files (`Enabled: false`). Privilege:
`Sys.Modify` on `/nodes/{node}`; reading takes `Sys.Audit`.

**Host firewall.** Lets one machine reach a port of the node itself, without adding it
to the `management` IPSet, which also opens SSH:

```sh
pvecli node firewall ls                                           # in order of evaluation
pvecli node firewall allow --dport 8006 --source 192.0.2.30 --comment "dashboard"
pvecli node firewall rm 3 --dry-run                               # shows which rule 3 is
pvecli node firewall rm 3
```

PVE puts a new rule first, which shifts every position after it. `rm` therefore prints
the rule it targets, and PVE refuses the removal if the rules change in between. In a
terminal, `allow` and `rm` ask for confirmation; without one they run without `--yes`,
like `lxc firewall`. Rules only filter once the datacenter firewall is on. Privilege:
`Sys.Modify` on `/nodes/{node}`.

**Hardening a node.** `node audit` reads, `node harden` changes:

```sh
pvecli node audit --ssh                        # firewall, second factor, tokens, backups, updates, sshd
pvecli node harden --dry-run                   # reads the node, prints the plan and the script
pvecli node harden --allow 10.8.0.0/24         # also let a VPN reach the web UI and SSH
```

`harden` turns on the datacenter firewall (inbound denied by default) and restricts SSH to
keys. It works over SSH as root. Before any change it arms a timer on the node that restores
the previous state after 3 minutes. pvecli then opens a new API connection and a new SSH
connection, and disarms the timer only if both succeed. Networks added to the `management`
IPSet stay. It refuses clusters and the nftables backend. Two-factor authentication stays a
manual step in the web UI.

`audit` reports `inconnu`, never `ok`, for anything the token cannot read. `PVEAuditor` on `/`
covers most checks. It exits 0 even with alerts.

**VM firewall.** Same commands as `lxc firewall`, with `--dry-run` and `--yes`:

```sh
pvecli vm firewall allow 100 --dport 22 --source 192.0.2.0/24   # open first
pvecli vm firewall enable 100                                   # then deny the rest
pvecli vm firewall show 100
```

`enable` sets `firewall=1` on every network card of the VM and keeps DHCP working. A VM owned
by Terraform is refused: the next apply would reset the card. Add `firewall = true` to its
`network_device` block instead.

**Should I upgrade the node?**

```sh
pvecli node updates              # verdict, pve-manager installed → candidate, kernel, top packages
pvecli node updates --all        # every pending package
pvecli node updates --sync       # run `apt update` on the node first, and follow the task
pvecli node updates --exit-code  # 0 up to date, 10 updates pending, 11 reboot required
```

The answer comes from the node's own package index, which PVE refreshes daily
(`pve-daily-update.timer`); `--sync` refreshes it now. Besides the pending
packages it reports whether the upgrade brings a new kernel, whether a kernel
newer than the running one is **already** installed (reboot pending, upgrade or
not), whether `pveproxy`/`pvedaemon` still run an older `pve-manager`, and any
package that changes **major** version, which usually means a repository points
at the next series. Listing the full set of pending updates takes `Sys.Modify`
(`GET /apt/update`); without it the command falls back to the Proxmox packages
of `/apt/versions` (`Sys.Audit`) and says the answer is partial. It never
installs anything. Installation is `pvecli node upgrade`.

```sh
pvecli node upgrade --dry-run     # the exact script, no SSH call, no API call
pvecli node upgrade               # apt full-upgrade over SSH, then the onboot list
pvecli node upgrade --reboot      # same, and reboot only if a newer kernel is installed
```

The API still has no `full-upgrade` endpoint (`POST /apt/update` is only
`apt-get update`), so the command uses the same SSH path as `node nag`: your
`ssh`, `BatchMode`, the script on stdin. It runs `apt-get full-upgrade`, never
`apt upgrade`, and keeps configuration files you already changed. It does not
reboot on its own. When a newer kernel is on disk it prints which running
guests lack `onboot=1` (they stay down) and which stopped guests have
`onboot=1` (they will start). `--reboot` reboots only in that kernel case,
after that list, and waits for an uptime that falls, the same proof as
`node reboot`. `pvecli upgrade` with no `node` replaces this binary. It does
not touch the node.

## Configuration

Layered, in decreasing priority: **flags → environment → config file →
defaults**.

```yaml
# ~/.config/pvecli/config.yaml
current_context: lab
contexts:
  lab:
    endpoint: https://proxmox.example:8006
    token_id: automation@pve!pvectl
    node: pve
    tls:
      fingerprint: "9F:3D:1A:55:..."      # self-signed node: pin it
      # server_name: pve.example.ts.net  # ACME/Tailscale certificate reached by LAN address
    secret_command: pass show pve/token   # optional — its stdout IS the secret
    secret_source: command                # optional — pin the lookup to one source
```

Environment variables — `PVE_API_URL`, `PVE_API_TOKEN_ID`,
`PVE_API_TOKEN_SECRET`, `PVE_INSECURE` — are named to stay interoperable with
the `pve-api` bash client from the reference lab.

**`token_secret` is rejected inside the config file**, with an error naming the
line to delete and pointing at the three sources instead. A config file is
something you eventually commit. `secret_command` is the way to keep a secret
that lives in a file usable without exporting anything: what is written down is
the *command*, never the value. `secret_source` pins the lookup to a single
source, so a mistake shows up as an error instead of being silently caught by a
staler source.

`pvecli config show` prints the *effective* configuration together with the
layer each value won on, so the precedence is observable rather than assumed:

```
contexte      lab                        (fichier)
endpoint      https://autre:8006         (env PVE_API_URL)
node          pve                        (fichier)
token_secret  <défini>                   (env PVE_API_TOKEN_SECRET)
```

### Reaching a node published behind Cloudflare Access

A tunnel can publish the Proxmox interface itself, not just a service in a
guest — the origin then needs `--no-tls-verify`, because PVE serves its API
under a self-signed certificate:

```sh
pvecli cf route add pve.example.com --tunnel lab-pve \
    --service https://192.168.1.23:8006 --no-tls-verify
```

Put a Cloudflare Access application in front of that hostname and the browser
gets a login screen. A CLI does not: Access turns away anything that is not a
browser, so `pvecli` presents a **service token**, from the environment only:

```sh
export PVE_API_URL="https://pve.example.com"
export CF_ACCESS_CLIENT_ID="…"
export CF_ACCESS_CLIENT_SECRET="…"
```

Both or neither — half a service token is refused before a socket is opened,
because Cloudflare would answer it with a 403 indistinguishable from a Proxmox
permission error. Through the tunnel the certificate is Cloudflare's, publicly
valid: **no `tls.fingerprint`, and no `--insecure`**. The pinned fingerprint of
the node is only meaningful on the LAN.

## Development

```sh
make build         # compile with -ldflags version injection
make test          # unit tests — no node needed
make lint          # go vet + golangci-lint
make cover         # coverage, FAILING under 70 % on internal/pve and internal/service
make fmt           # gofmt
make integration   # tests against a REAL node, VMIDs 900-999 only
make release       # static binaries + SHA256SUMS
make help          # every target
```

CI runs `make lint test cover` and nothing else: what breaks on the runner has
to reproduce locally with the same command. It never touches a node — the
integration tests sit behind a `//go:build integration` tag and are launched by
hand. CI still type-checks them, because a test nobody can compile is a test
nobody will run and it will never say so.

Two of the tests are project guardrails rather than unit tests, and neither is
skippable: one scans the whole `--verbose` output for the token secret, the
other fails on any endpoint the client declares and `docs/API-MAP.md` does not
document.

Exit codes: `0` success · `1` generic · `2` usage · `3` auth/authz ·
`4` PVE task failed · `5` confirmation refused.

## Roadmap

| Milestone | Scope | Proof that closes it | State |
| --- | --- | --- | --- |
| **M0** Foundation | Cobra skeleton, layered config, token auth, TLS pinning, error triage | `pvecli version` returns the node's real version, TLS verified, non-root token | ✅ 9/9 |
| **M1** Read | Full read-only inventory, renderers, test harness | `pvecli vm ls -o json \| jq` works | ✅ 8/8 |
| **M2** Tasks & state | UPID parsing, polling, write guardrails, start/stop | A `stop` shows the UPID, waits for `exitstatus`, re-reads state | ✅ 6/6 — closed by the container M3 produced: `lxc stop 120` shows the UPID, waits, re-reads `stopped` |
| **M3** Lifecycle | create / clone / set / snapshot / template / rm, VM **and** LXC | A cloud-init template cloned end to end without the web UI | ✅ 8/8 — template 9000 built, cloned to 212, clone reachable over SSH; unprivileged container 120 created, cloned and destroyed; `vm rm` refuses a `managed` guest |
| **M4** ACL & security | Users, tokens, ACLs, diagnosing a 403 | A `403` provoked, diagnosed, fixed by ACL — not by escalation | ✅ 5/5 — throwaway token with no ACL → `403`; `whoami --can` says why; one targeted ACL on `/vms/120` fixes it; token revoked |
| **M5** Backup & DR | vzdump, restore, timed disaster-recovery drill | A destroyed VM restored, RPO/RTO measured | ✅ 4/4 — VM 212 backed up, destroyed, restored, service answering again. **RPO 19 s, RTO 20 s**, both measured, and what the archive did not hold written down |
| **M6** IaC | Dynamic inventory, drift detection, Terraform/Ansible wrappers | `iac drift` catches a change made outside Terraform | ✅ 8/8 — Terraform created VM 210 in 23 s, `iac inventory` found its address through the guest agent, Ansible deployed **native Nginx on :80 and containerised Caddy on :8080**, both idempotent on the second pass and both verified on their **body**, not their status code. An out-of-band `memory=3072` was caught by `iac drift` and resorbed by `iac apply` |
| **M7** Polish | Network, pools, migration, completion, CI, release | Binary installed and usable from the node | ✅ 7/7 — `net ls` shows pending changes read from **outside** `data`; pools created and emptied; a 64 MiB ISO fetched **by the node** with its checksum enforced, and a local file pushed by multipart; `migrate` explains what a single node cannot do; dynamic completion at `Tab`; CI failing under 70 % coverage; **and the binary answering `doctor` from the node itself, over `https://localhost:8006`** |
| **M8** Rename | `pvectl` → `pvecli`, everywhere the code names itself | Suite green at every step; the PVE token `automation@pve!pvectl` deliberately **not** renamed — it is an identity on the node, with ACLs attached, not a name this tool gets to choose | ✅ — `doctor` still returns four ✓ against the live node |
| **M9** Service catalogue | `vm declare`, embedded catalogue, Ansible roles, connection block | A VM declared in one command, built, resized and verified without writing a line of HCL | ✅ — VM 220 built in **18 s**, docker 29.7.1 + PostgreSQL 17.10 installed, second Ansible pass at `changed=0`, then grown to **16 GiB / 25 GiB** by re-declaring and re-applying, verified from the API *and* from inside the guest. Two collisions found only by running it against the real lab repo: a `site.yml` and a `requirements.yml` it would have overwritten |
| **M10** Cloudflare | Tunnels, ingress table, DNS, `cloudflared` role | A service reachable from the web with no port opened | ✅ — *remotely-managed* tunnels, so the ingress table lives in the API rather than in a `config.yml` inside the guest; proxied CNAME; `cloudflared` Ansible role. The model is **outbound**: nothing listens, no port is opened on the box |
| **M11** Delegated access | `access user create`, `vm create --pool`, `cf access` apps/policies/service tokens, `--no-tls-verify` | Someone else creates, resizes and destroys **their** VMs, from the internet, without seeing the rest of the lab | 🟡 code and tests done — the live proof waits on the sequence being played against the lab: `access user create` → `pool create` → three ACLs → `cf access app/policy/token` → `cf route add`. Measured on 08-03: the ACL step returns `403 (/access/acl, Permissions.Modify)` for the `pvectl` token, so this sequence needs an `Administrator` identity too |
| **M12** Bootstrap & secret | `pvecli login`, three secret sources, `auth set-secret\|status`, auto-update timer | The first token minted without SSHing to the node, and its secret reachable without exporting anything | ✅ — `automation@pve!pvectl-cc` minted by `pvecli login` on 2026-08-01; on 08-02 its secret was reached through `secret_command` on the Linux box with no environment variable exported, and `doctor` went green again |
| **M13** Operations | `vm agent exec`, `lxc exec`, `lxc firewall`, `fw ipset`, `backup job`, `access role add` | The guests operated from the API alone — no SSH, no `pct`, and the backup that will exist on the day of the outage is the *scheduled* one | 🟡 code complete — `lxc exec` and `lxc firewall` verified live against LXC 221 (`policy_in DROP`, 5432/7700 allowed from one address); `backup job ls` answers against the node and shows **no scheduled job at all**, which is the finding that motivated the lot. Job **writes** need `Sys.Modify` on `/`, which only `Administrator` carries among the built-in roles — `access role add` (PVX-077) shipped on 08-02 to mint the custom role that grants it *without* handing over the node — but on 08-03 that command **hit the same wall**: creating a least-privilege role itself needs `Sys.Modify` on `/access`, and `PVEAdmin`, which `pvecli login` attaches by default, does not carry it. Closing M13 needs an `Administrator` identity the tool does not mint |
| **—** Since M13 | `caddy` in the catalogue, `storage def`, `node reboot`, API-MAP coverage by (method, path) | — | ✅ — PVX-082 → 085, delivered 08-02 → 08-03, not yet gathered into a lot |

Full backlog: [`stories/`](stories/) — M0 → M7 story by story, each with
acceptance criteria, a proof command, and the thing it is supposed to teach;
everything after M7 lives in [`stories/BACKLOG.md`](stories/BACKLOG.md).
Product requirements: [`prd.md`](prd.md) — frozen at the v1 scope (M0 → M7).

## Stack

Go · [Cobra](https://github.com/spf13/cobra) · Proxmox VE 9.x REST API ·
Terraform ([`bpg/proxmox`](https://github.com/bpg/terraform-provider-proxmox)) ·
Ansible

Learning material this project follows:
[MakFly/proxmox-practice-lab](https://github.com/MakFly/proxmox-practice-lab).

## License

MIT
