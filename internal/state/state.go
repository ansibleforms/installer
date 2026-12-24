// Package state remembers what the installer installed, so an upgrade, a backup or an
// uninstall later on knows where and how without asking again.
package state

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// Mode is how AnsibleForms runs.
type Mode string

const (
	// Compose: Docker Compose, on Docker or Podman.
	Compose Mode = "compose"
	// Kubernetes: the Helm chart, on a cluster.
	Kubernetes Mode = "kubernetes"
	// Native: directly on the server, no containers: Node.js, systemd services and, for a
	// controller, MariaDB from the distribution's packages.
	Native Mode = "native"
)

// State is one installation.
type State struct {
	// Mode is compose, kubernetes or native.
	Mode Mode `json:"mode"`
	// Role is controller (the app, its database and a local RTE), runner (an RTE alone, for a
	// controller elsewhere) or builder (the RTE builder alone, for a controller elsewhere).
	Role string `json:"role"`
	// Version is the AnsibleForms version installed.
	Version string `json:"version"`
	// InstalledAt and UpdatedAt are when it was installed and last upgraded.
	InstalledAt time.Time `json:"installedAt"`
	UpdatedAt   time.Time `json:"updatedAt"`

	// Compose and native : the runtime (docker, podman ; none for native), the folder, the
	// instance name (its containers' prefix, or its services' and system user's name), the
	// web port and whether it serves HTTPS.
	Runtime string `json:"runtime,omitempty"`
	Dir     string `json:"dir,omitempty"`
	Name    string `json:"name,omitempty"`
	Port    int    `json:"port,omitempty"`
	HTTPS   bool   `json:"https,omitempty"`
	// Project is the compose project, when it is not the instance name: an installation made
	// by hand from the docker repository and taken over later (its project is its folder's
	// name, its containers af_db, af_app and af_rte). Empty: the instance name.
	Project string `json:"project,omitempty"`
	// DatabaseMode: a Runner of 7.2 taken over as it ran, in the deprecated database mode
	// (its RTE holds the app's database settings). Its next upgrade moves it to a socket mode
	// with the installer's Runner layout, keeping its runner's name and token, then clears it.
	DatabaseMode bool `json:"databaseMode,omitempty"`

	// Kubernetes : the namespace, the Helm release, the values file the installer wrote, the
	// person's own values file (--values, applied after it on every upgrade too) and the
	// address the ingress serves.
	Namespace   string `json:"namespace,omitempty"`
	Release     string `json:"release,omitempty"`
	ValuesFile  string `json:"valuesFile,omitempty"`
	ExtraValues string `json:"extraValues,omitempty"`
	URL         string `json:"url,omitempty"`
	// MySQLImage is the chart's MySQL image a rollback kept: its files are of a newer MySQL than
	// the previous chart's, which cannot start on them. Every chart before 7.7.0 runs it instead.
	MySQLImage string `json:"mysqlImage,omitempty"`
}

// ErrNone says nothing was installed by the installer on this server (for this user).
var ErrNone = errors.New("no AnsibleForms installation found: run the installer to install one first")

// Path is where the state is kept: /etc/ansibleforms for root, else the user's own config.
//
// Returns:
//
//	The file's path.
func Path() string {
	if geteuid() == 0 {
		return "/etc/ansibleforms/installer.json"
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		dir = filepath.Join(os.Getenv("HOME"), ".config")
	}
	return filepath.Join(dir, "ansibleforms", "installer.json")
}

// geteuid tells the user the installer runs as; the tests pretend to be root.
var geteuid = os.Geteuid

// Load reads the state.
//
// Returns:
//
//	The installation.
//
// Errors:
//
//	ErrNone when there is none, else when the file cannot be read.
func Load() (*State, error) {
	data, err := os.ReadFile(Path())
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNone
	}
	if err != nil {
		return nil, err
	}
	var s State
	if err := json.Unmarshal(data, &s); err != nil {
		return nil, fmt.Errorf("reading %s: %w", Path(), err)
	}
	return &s, nil
}

// Save writes the state, readable by its owner only (it names where the secrets are).
//
// Errors:
//
//	When the file cannot be written.
func (s *State) Save() error {
	p := Path()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	// a State is plain strings, numbers and times : it always marshals
	data, _ := json.MarshalIndent(s, "", "  ")
	return os.WriteFile(p, append(data, '\n'), 0o600)
}

// Remove forgets the installation (after an uninstall).
//
// Errors:
//
//	When the file exists and cannot be removed.
func Remove() error {
	err := os.Remove(Path())
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}
