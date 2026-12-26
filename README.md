# AnsibleForms Installer

[![CI](https://img.shields.io/github/actions/workflow/status/ansibleforms/installer/ci.yml?branch=main&label=CI)](https://github.com/ansibleforms/installer/actions/workflows/ci.yml)
[![License](https://img.shields.io/badge/license-GPL--3.0-blue)](LICENSE)
[![Docs](https://img.shields.io/badge/docs-ansibleforms.com-informational)](https://ansibleforms.com)

The installer that sets up [AnsibleForms](https://github.com/ansibleforms/ansibleforms) on a Linux server in one command, written in Go.
It installs or upgrades a controller (the app), a Runner (runs playbooks) or a Builder (builds the RTE images).

```bash
curl -fsSL https://ansibleforms.com/install | sh
```

## Features

A full-screen wizard asks one question at a time, with Esc to go back and a review before anything changes.

- **Eleven languages:** the app's languages, taken from the server's locale or chosen first
- **Release notes first:** breaking changes and deprecations are shown before anything changes
- **Controller, Runner or Builder:** the whole application, or a Runner or a Builder that joins it
- **Docker, Podman, Kubernetes or native:** Compose, the Helm chart, or systemd services, no container engine
- **Container engine included:** installs Docker or Podman when neither is on the server, after asking
- **Linux on amd64 and arm64:** as root or as a user; a native install and a new engine need root
- **Safe upgrades:** backs up the database first and rolls back if the new version does not respond
- **Finds what is there:** takes over an AnsibleForms installed by hand, by Helm or natively
- **Unattended mode:** every question has a flag, and `--yes` answers the rest with their defaults

## Roles

The wizard asks early what to install: the whole application, or a part that joins an AnsibleForms installed elsewhere.

| Role | What it is | Runs on |
|---|---|---|
| Controller | the web interface, its database and its own Runner | Docker, Podman, Kubernetes or native |
| Runner | the component that runs the playbooks of a controller elsewhere, outbound or inbound | Docker, Podman, Kubernetes or native |
| Builder | the component that builds the RTE images a controller defines and pushes them to a registry | Docker, Podman, Kubernetes or native |

A Runner or a Builder asks the controller's address and joins by join token or approval; on Kubernetes, a chart mode.

A Builder needs a controller at AnsibleForms 7.9.0 or later, where it is approved under Connections > Builders.

## Commands

The install script keeps the binary as `ansibleforms-installer`, for the upgrades, backups and status later on:

- **Where:** `/usr/local/bin` for root, else `~/.local/bin`.
- **With sudo:** give its full path, as sudo's `secure_path` often leaves out `/usr/local/bin`.

Without a command it installs, and `ansibleforms-installer --help` lists every flag. Its commands:

| Command | What it does |
|---|---|
| `install` | install AnsibleForms, as a controller, a Runner or a Builder (the default) |
| `upgrade` | upgrade to a newer version, showing its release notes first |
| `status` | show the installation and its containers or pods |
| `backup` | back up the database now |
| `release-notes` | show the release notes of a version |
| `uninstall` | remove the installation, keeping its data unless asked otherwise |
| `version` | print the installer's version |

## Existing installations

Run `upgrade` or `install` on a server with an AnsibleForms installed by hand, by Helm or natively: the installer shows what it found,
takes it over once you confirm and upgrades it in place, or says why it cannot.

## Documentation

The installer's reference lives on [ansibleforms.com](https://ansibleforms.com), with the rest of the AnsibleForms documentation:

| Page | What it covers |
|---|---|
| [The installer](https://ansibleforms.com/installation/installer.html) | What it installs, the install script and the wizard's steps |
| [Compose on Podman](https://ansibleforms.com/installation/installer.html#the-wizard) | Under Engine: compose through podman-compose, else Podman's socket, else podman-compose installed |
| [A Runner](https://ansibleforms.com/installation/installer.html#a-runner) | The Runner role: outbound or inbound, its join and its certificate |
| [A Builder](https://ansibleforms.com/installation/installer.html#a-builder) | The Builder role, on rootless Podman too, and a native Builder with BuildKit |
| [Kubernetes](https://ansibleforms.com/installation/installer.html#kubernetes) | The three roles on Kubernetes, values files of your own and `AF_CHART` |
| [Commands](https://ansibleforms.com/installation/installer.html#commands) | Every command, and where the installer keeps its state |
| [Flags](https://ansibleforms.com/installation/installer.html#flags) | Every flag, and the question it answers |
| [Unattended](https://ansibleforms.com/installation/installer.html#unattended) | Installing with `--yes` and the flags, with examples for each role |
| [An existing installation](https://ansibleforms.com/installation/installer.html#an-existing-installation) | What it finds on a server, and when it takes it over |
| [Upgrade](https://ansibleforms.com/installation/installer.html#upgrade) | The backup, the rollback and the files an upgrade brings up to date |
| [Native install](https://ansibleforms.com/installation/native.html) | AnsibleForms as systemd services, without containers |
| [Kubernetes with Helm](https://ansibleforms.com/installation/kubernetes.html) | The Helm chart by hand, and its runner and builder modes |
| [Release notes](https://ansibleforms.com/changelog.html) | Every AnsibleForms release, with its breaking changes |

## The AnsibleForms ecosystem

The repositories that make up AnsibleForms:

| Repository | Description |
| ---------- | ----------- |
| [controller](https://github.com/ansibleforms/ansibleforms) | The Controller: self-service forms, Designer, REST API and jobs |
| [installer](https://github.com/ansibleforms/installer) | Installs or upgrades a Controller, Runner or Builder in one command |
| [docker](https://github.com/ansibleforms/docker) | Docker Compose setup for the Controller, with MySQL and samples |
| [helm-charts](https://github.com/ansibleforms/helm-charts) | Helm chart for the Controller and its database on Kubernetes |
| [runner](https://github.com/ansibleforms/runner) | The Runner: runs the Controller's playbooks and workflows in containers |
| [builder](https://github.com/ansibleforms/builder) | The Builder: builds the Ansible execution environments |
| [rte](https://github.com/ansibleforms/rte) | Ready-made Ansible execution environments (RTE): base, core and full |
| [website](https://github.com/ansibleforms/website) | Source of the documentation at ansibleforms.com |

## Contributing

Contributions are welcome. Start with these files:

- [CONTRIBUTING.md](CONTRIBUTING.md): how to build it, try a release candidate, propose a change and release it
- [CHANGELOG.md](CHANGELOG.md): the changes in every installer release
- [SECURITY.md](SECURITY.md): how to report a security issue

## License

[GPL-3.0](LICENSE).
