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
- **Docker, Podman, Kubernetes or native:** Compose, the Helm chart, or systemd services, no containers
- **Container engine included:** installs Docker or Podman when neither is on the server, after asking
- **Safe upgrades:** backs up the database first and rolls back if the new version does not respond
- **Finds what is there:** takes over an AnsibleForms installed by hand, by Helm or natively
- **Unattended mode:** every question has a flag, and `--yes` answers the rest with their defaults

## Roles

The first question is what to install: the whole application, or a part that joins an AnsibleForms installed elsewhere.

| Role | What it is | Runs on |
|---|---|---|
| Controller | the web interface, its database and its own Runner | Docker, Podman, Kubernetes or native |
| Runner | the component that runs the playbooks of a controller elsewhere, outbound or inbound | Docker, Podman, Kubernetes or native |
| Builder | the component that builds the RTE images a controller defines and pushes them to a registry | Docker, Podman, Kubernetes or native |

A Runner and a Builder ask for the controller's address, then join it with a join token or wait for an admin's approval.
On Docker and Podman an upgrade writes their compose file again for the new version; on Kubernetes they are the Helm chart's runner and builder modes,
installed and upgraded through `helm` with the values the installer keeps.

A Builder has a few needs of its own:

- **Controller:** AnsibleForms 7.9.0 or later; it is approved under Connections > Builders.
- **Native:** as root, the builder runs as a systemd service of its own user, BuildKit as a root service.
- **Kubernetes:** the installer labels its namespace privileged.
- **Rootless Podman:** it runs as the container's root, privileged in your user namespace only.

On Podman, compose runs through podman-compose when it is installed, else through Podman's socket, which the installer starts,
or through podman-compose installed by the installer when it runs as root.

## Versions

The installer's version follows the app's: each AnsibleForms release comes with an installer of the same version, which installs it.
Every release on the [Releases](https://github.com/ansibleforms/installer/releases) page has binaries for Linux on amd64 and arm64.
[CHANGELOG.md](CHANGELOG.md) lists what changed in the installer itself with each release, beside the version it installs.

## Commands

The install script keeps the binary as `ansibleforms-installer`, which installs when run without a command.
Run `ansibleforms-installer --help` to see every flag.

- **Where:** `/usr/local/bin` for root, else `~/.local/bin`.
- **With sudo:** give its full path, as sudo's `secure_path` often leaves out `/usr/local/bin`.
- **Another chart:** on Kubernetes, `AF_CHART` names a chart folder, a `.tgz` or a mirror's address.
- **A release candidate:** on Docker and Podman, `--version 7.9.0` with its images in `AF_APP_IMAGE`, `AF_RUNNER_IMAGE` and `AF_RTE_IMAGE`.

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

The installer upgrades any AnsibleForms already running on a server, whether it was installed manually or by the installer, on Docker or Podman, from the Helm chart, or natively. Run `upgrade` (or `install`) on that server: the installer detects it, shows what it found, and takes over one it didn't install only once you confirm. It then upgrades it in place: it adds any new settings to `.env`, backs up the files it changes first, and rolls them back if the upgrade fails. Installations it can't take over are listed with the reason and what to do by hand.

## Contributing

Contributions are welcome. Start with these files:

- [CONTRIBUTING.md](CONTRIBUTING.md): how to build the installer, propose a change, and how it is released
- [CHANGELOG.md](CHANGELOG.md): the changes in every installer release
- [SECURITY.md](SECURITY.md): how to report a security issue

## License

[GPL-3.0](LICENSE).
