# Changelog

## Unreleased

## 7.14.0

AnsibleForms 7.14.0.

### Changed

- **Defaults to AnsibleForms 7.14.0**: `install` and `upgrade` go to it unless `--version` says
  otherwise. See the [7.14.0 release notes](https://github.com/ansibleforms/ansibleforms/releases/tag/7.14.0).

### Fixed

- **Moving a Runner of 7.2 sees that the new one is connected**: it waited 4 minutes and offered to go
  back, or did not say why the runner was refused, when the new one is 7.8.0 or newer
  ([#69](https://github.com/ansibleforms/installer/issues/69)).
- **An upgrade on Kubernetes goes on with an external database**: the installer says that it cannot
  back it up and asks whether you did; unattended, `--yes` says so. When nothing was upgraded yet, it no
  longer offers a rollback ([#70](https://github.com/ansibleforms/installer/issues/70)).
- **A rollback to a version before 7.11.0 brings back its roles, categories and constants**: the
  upgrade saves `config.yaml` first, and the rollback puts it back and moves the new folders aside
  ([#71](https://github.com/ansibleforms/installer/issues/71)).
- **An upgrade on Kubernetes checks what MySQL 9.7 needs**: it stops before anything changes, with what
  to do, when `mysql.config` or a database user still needs `mysql_native_password`. A rollback to a
  version before 7.7.0 keeps MySQL 9.7, as MySQL 8.4 cannot start on its files
  ([#72](https://github.com/ansibleforms/installer/issues/72)).
- **An upgrade no longer replaces your roles and categories with the demo ones**: if it did, and
  `data/config.yaml` still has its `roles:`, rename `data/roles` to `data/roles.demo` and restart the app,
  and the same for `categories:` ([#77](https://github.com/ansibleforms/installer/issues/77)).

## 7.13.0

AnsibleForms 7.13.0.

### Changed

- **Defaults to AnsibleForms 7.13.0**: `install` and `upgrade` go to it unless `--version` says
  otherwise. See the [7.13.0 release notes](https://github.com/ansibleforms/ansibleforms/releases/tag/7.13.0).

## 7.12.0

AnsibleForms 7.12.0.

### Changed

- **Defaults to AnsibleForms 7.12.0**: `install` and `upgrade` go to it unless `--version` says
  otherwise. See the [7.12.0 release notes](https://github.com/ansibleforms/ansibleforms/releases/tag/7.12.0).

### Fixed

- **A runner's jobs may write the roles and collections**: the Galaxy install playbook works again
  ([ansibleforms/ansibleforms#1758](https://github.com/ansibleforms/ansibleforms/issues/1758)).

## 7.11.0

AnsibleForms 7.11.0.

### Changed

- **Defaults to AnsibleForms 7.11.0**: `install` and `upgrade` go to it unless `--version` says
  otherwise. See the [7.11.0 release notes](https://github.com/ansibleforms/ansibleforms/releases/tag/7.11.0).

## 7.10.0

AnsibleForms 7.10.0.

### Changed

- **Defaults to AnsibleForms 7.10.0**: `install` and `upgrade` go to it unless `--version` says
  otherwise. See the [7.10.0 release notes](https://github.com/ansibleforms/ansibleforms/releases/tag/7.10.0).

## 7.9.0

AnsibleForms 7.9.0.

### Added

- **A third role, Builder**: the RTE builder (`ansibleforms-rte-builder`) that builds the RTE images
  a controller defines, on Docker, Podman or Kubernetes (the chart's builder mode). Asked like a
  Runner: the controller's address, its name, a join token or an admin's approval under
  Connections > Builders, and the controller's certificate. Its compose file runs it with the
  security options its rootless BuildKit needs and a volume of its own. On rootless Podman it runs
  as the container's root in privileged mode, which is the server user's own id and privileged in
  that user's namespace only. An upgrade writes it again for the new version, and a Builder
  installed by the installer is found and taken over. It needs a controller at AnsibleForms 7.9.0
  or later. On Kubernetes its namespace is created if needed and labelled to admit privileged pods
  (`pod-security.kubernetes.io/enforce=privileged`), which its rootless BuildKit needs; when the
  installer may not, it stops and says what a cluster admin runs.
- **A native Builder**: `--mode native --role builder` installs the builder directly on the server,
  as root, without Docker or Podman. Its static binary comes from the builder's release at the
  controller's version and BuildKit from moby/buildkit's release that the installer pins, each
  checked against its SHA-256. BuildKit runs as the root service `ansibleforms-buildkitd`, its
  socket open to the builder's group only, and the builder as the service of its own system user.
  An upgrade moves the builder to the new version and BuildKit to the installer's, an uninstall
  removes both services, and a native Builder is found and taken over. Without root it is refused,
  saying to run the installer with sudo or to use Docker, Podman or Kubernetes.
- **`AF_CHART` names the chart to install from on Kubernetes**: a chart folder or `.tgz`, such as a
  test build or a copy for an air-gapped cluster, or a mirror's address, in place of the published
  chart. Installs and upgrades both use it.
- **Upgrading to a release candidate on Docker and Podman**: with `AF_APP_IMAGE` naming a
  candidate's image, an upgrade with `--version 7.9.0` takes the app's `7.9.0-rc.1538.38` as that
  version, where it rolled back saying the app reported another one.

### Changed

- **Defaults to AnsibleForms 7.9.0**: `install` and `upgrade` go to it unless `--version` says
  otherwise. See the [7.9.0 release notes](https://github.com/ansibleforms/ansibleforms/releases/tag/7.9.0).
- **Podman goes on past images it cannot pull**: an image only on the server, such as a test build,
  is warned about and used, as Docker already does.
- **The RTE is the Runner written in Go, on Docker and Podman**: it starts each playbook in a
  container of its own from `ansibleforms-rte-full`, through the engine's socket, which gives it
  that engine's rights on the server. An upgrade switches an existing RTE in place, under the same
  name, token and runner; `data/ansible`, the SSH key and the pip libraries still reach every job,
  and so do the vars files and uploads, read-only, at their paths in the app.

### Fixed

- **An upgrade on Docker and Podman leaves MySQL's files to MySQL**: when the new version added a
  file to `data`, the installer gave the whole folder to uid 1000, `data/mysql/db` included, and the
  running MySQL could no longer write its redo log, nor delete its tables on a rollback's restore.
  Only the files added, and the folders made for them, are given to the containers' user now.
- **A failed upgrade's rollback restores the database**: the backup held MySQL's GTID state, which
  the same MySQL refused to take back (`GTID_PURGED cannot be changed`), so the rollback stopped
  with the app down. Backups are now made without it, on Docker, Podman and Kubernetes.
- **Keeping the data on Kubernetes keeps it**: an uninstall that kept the data still deleted the
  volumes and the keys Secret. From chart 7.9.0 the chart keeps them, and the installer lists what
  stayed with the command that deletes it. Installing the same release again reuses them, a Runner's
  or a Builder's token included, so the controller still knows it. Deleting the data deletes the
  namespace, and everything kept in it.
- **A Kubernetes upgrade applies your `--values` file again**: it was given to the install only, so
  an upgrade put the chart's defaults back for what it set (an external database, resources, a
  volume's size, which a cluster may refuse to change). The installer keeps its path, and an
  upgrade's own `--values` takes its place. At the installed version, `upgrade --values` applies a
  changed file again, where it said there was nothing to upgrade.
- **A step's help no longer shows under the next question**: when a flag answered a question, such
  as `--release`, its help was left for the next one, and the Storage step read "Its name under
  Connections > Builders."
- **Compose on Podman works without Podman's socket running**: `podman compose` may pick Docker's
  compose plugin, which fails when Podman's API socket is not running. The installer runs it through
  podman-compose when it is installed (a `PODMAN_COMPOSE_PROVIDER` of your own is kept), else starts
  the socket with `systemctl`, else installs podman-compose as root after asking. When none of it
  works it stops before changing anything, naming both fixes.

## 7.8.0

AnsibleForms 7.8.0.

### Changed

- **Defaults to AnsibleForms 7.8.0**: `install` and `upgrade` go to it unless `--version` says
  otherwise. See the [7.8.0 release notes](https://github.com/ansibleforms/ansibleforms/releases/tag/7.8.0).

### Fixed

- **Commands run without a terminal no longer stop at the language question**: under cron,
  systemd or `docker exec` without `-i`, `status`, `backup` and `uninstall` run unattended.

## 7.7.0

AnsibleForms 7.7.0.

### Changed

- **Defaults to AnsibleForms 7.7.0**: `install` and `upgrade` go to it unless `--version` says
  otherwise. See the [7.7.0 release notes](https://github.com/ansibleforms/ansibleforms/releases/tag/7.7.0).

### Added

- **Upgrades move the database from MySQL 8.4 to 9.7 LTS safely**: root and the app's user move
  to `caching_sha2_password` with their passwords from the `.env`, and `data/mysql/my.cnf` drops
  the `mysql_native_password` line MySQL 9 refuses to start with. Any other user still on
  `mysql_native_password` stops the upgrade before anything changes, with the commands to move
  it by hand. A rollback after the new MySQL started keeps its data aside and loads the backup.
- **A rollback past MySQL 9.7 keeps the other database users**: they are saved next to the backup
  before the switch and made again with their passwords and grants. Other databases stay in the
  data folder kept aside, which the rollback names.

## 7.6.0

AnsibleForms 7.6.0.

### Changed

- **Defaults to AnsibleForms 7.6.0**: `install` and `upgrade` go to it unless `--version` says
  otherwise. See the [7.6.0 release notes](https://github.com/ansibleforms/ansibleforms/releases/tag/7.6.0).

## 7.5.0

AnsibleForms 7.5.0.

### Changed

- **Defaults to AnsibleForms 7.5.0**: `install` and `upgrade` go to it unless `--version` says
  otherwise. See the [7.5.0 release notes](https://github.com/ansibleforms/ansibleforms/releases/tag/7.5.0).

## 7.4.2

AnsibleForms 7.4.2.

### Changed

- **Defaults to AnsibleForms 7.4.2**: `install` and `upgrade` go to it unless `--version` says
  otherwise. See the [7.4.2 release notes](https://github.com/ansibleforms/ansibleforms/releases/tag/7.4.2).

## 7.4.1

AnsibleForms 7.4.1.

### Changed

- **Defaults to AnsibleForms 7.4.1**: `install` and `upgrade` go to it unless `--version` says
  otherwise. See the [7.4.1 release notes](https://github.com/ansibleforms/ansibleforms/releases/tag/7.4.1).

## 7.4.0

AnsibleForms 7.4.0.

### Changed

- **Defaults to AnsibleForms 7.4.0**: `install` and `upgrade` go to it unless `--version` says
  otherwise. See the [7.4.0 release notes](https://github.com/ansibleforms/ansibleforms/releases/tag/7.4.0).

## 7.3.0

AnsibleForms 7.3.0, the installer's first release.

### Added

- **A full-screen wizard** that installs a controller (the whole application) or an RTE Runner
  that joins one with a join token, one question at a time, with a review before anything changes.
- **Docker, Podman, Kubernetes or native:** Docker Compose, the Helm chart (a Runner with the
  chart's runner mode too), or systemd services without containers. Docker or Podman is
  installed when neither is on the server, after asking.
- **Upgrades** that show the release notes first, back up the database and roll back when the
  new version does not respond. On Docker or Podman, `.env` gets the keys the new version needs
  and a shipped `data/seed.yaml` is replaced, both saved beside them first.
- **Existing installations are found** (Docker, Podman, Helm, native, or only answering on a
  port) and taken over, including one started from `docker-compose.yaml`. A 7.2 Runner in
  database mode moves to a socket mode on its upgrade. Workloads managed by Argo CD are left alone.
- **Inbound Runners over https**, with a pinned self-signed certificate of their own address.
- **Eleven languages**, the app's, and an unattended mode: every question has a flag, and
  `--yes` answers the rest with their defaults.
- **Defaults to AnsibleForms 7.3.0**. See the
  [7.3.0 release notes](https://github.com/ansibleforms/ansibleforms/releases/tag/7.3.0).
