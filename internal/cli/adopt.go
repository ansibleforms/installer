package cli

import (
	"context"
	"errors"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/ansibleforms/installer/internal/compose"
	"github.com/ansibleforms/installer/internal/detect"
	"github.com/ansibleforms/installer/internal/i18n"
	"github.com/ansibleforms/installer/internal/releases"
	"github.com/ansibleforms/installer/internal/state"
	"github.com/ansibleforms/installer/internal/ui"
)

// ─── an AnsibleForms the installer does not manage yet ────────────────────────

// findInstalls looks for an AnsibleForms on this server that has no installer.json: by hand
// from the docker repository, with Podman, by Helm, as systemd services, or answering on a
// port with no engine at all.
//
// Args:
//
//	ctx: the context, to cancel.
//
// Returns:
//
//	What was found.
func findInstalls(ctx context.Context) []detect.Install {
	ui.Step(i18n.T("detect.looking"))
	return detectFind(ctx)
}

// describe is one line about an installation found: its engine, role, version and place.
//
// Args:
//
//	i: the installation.
//
// Returns:
//
//	The line.
func describe(i detect.Install) string {
	engine := i18n.T("detect.engine_" + i.Engine)
	switch i.Engine {
	case detect.Docker, detect.Podman:
		engine = i18n.T("runtime." + i.Engine)
	}
	role := roleShort(i.Role)
	if i.Database != nil {
		// a Runner of 7.2 that still holds the database settings
		role += " (" + i18n.T("detect.databaseMode") + ")"
	}
	parts := []string{engine, role, orStr(i.Version, i18n.T("detect.versionUnknown")), i.Where()}
	if !i.Running {
		parts = append(parts, i18n.T("detect.stopped"))
	}
	return strings.Join(parts, " · ")
}

// reason explains why an installation found cannot be taken over, and what to do instead.
//
// Args:
//
//	i: the installation.
//
// Returns:
//
//	The explanation, "" when it can be.
func reason(i detect.Install) string {
	if i.Adoptable() {
		return ""
	}
	key := "detect.why_" + i.Problem
	if i.Problem == detect.Unmanaged && i.Role == detect.RoleRunner {
		// an RTE tells its version only with its token
		key = "detect.why_unmanagedRunner"
	}
	if i.Problem == detect.NoComposeFile && systemIsRoot() {
		// root may read any file : what stops it is the file's own (a mode, an SELinux label)
		key = "detect.why_noComposeFileRoot"
	}
	return i18n.T(key, "dir", i.Dir, "file", fileOf(i), "port", i.Port, "version", orStr(i.Version, i18n.T("detect.versionUnknown")), "app", orStr(i.ArgoApp, "?"))
}

// foundLine is an installation found on one line: what and where, and why it cannot be
// taken over after a colon when it cannot.
//
// Args:
//
//	i: the installation.
//
// Returns:
//
//	The line.
func foundLine(i detect.Install) string {
	// one found on a port only says "No engine" already
	if i.Adoptable() || i.Problem == detect.Unmanaged {
		return describe(i)
	}
	return describe(i) + ": " + i18n.T("detect.short_"+i.Problem, "app", orStr(i.ArgoApp, "?"), "file", fileOf(i))
}

// fileOf is the name of the file an installation's problem is about (its compose file, its
// .env), for the texts that name it.
//
// Args:
//
//	i: the installation.
//
// Returns:
//
//	The file's name, docker-compose.yml when the problem names none.
func fileOf(i detect.Install) string {
	if i.ProblemFile == "" {
		return "docker-compose.yml"
	}
	return filepath.Base(i.ProblemFile)
}

// current tells whether an installation found already runs the version the installer
// installs: taking it over then changes nothing, its next upgrade comes later. A Runner in
// database mode is never current, its move to a socket mode is an upgrade of its own.
//
// Args:
//
//	i: the installation.
//	latest: the version the installer installs (zero when unknown).
//
// Returns:
//
//	True when it runs that version or a newer one.
func current(i detect.Install, latest releases.Version) bool {
	if latest == (releases.Version{}) || i.Database != nil {
		return false
	}
	v, err := releases.ParseVersion(i.Version)
	return err == nil && v.Compare(latest) >= 0
}

// foundAdvice is what to do about the installations that cannot be taken over: the advice
// of each reason (its lines after the first), each line once. One found on a port only has
// none: the screen's own help already says a new installation could clash with it.
//
// Args:
//
//	found: the installations.
//
// Returns:
//
//	The lines, none when there is nothing to advise.
func foundAdvice(found []detect.Install) []string {
	var lines []string
	seen := map[string]bool{}
	for _, i := range found {
		if i.Adoptable() || i.Problem == detect.Unmanaged {
			continue
		}
		parts := strings.Split(reason(i), "\n")
		for _, l := range parts[1:] {
			if l = strings.TrimSpace(l); l != "" && !seen[l] {
				seen[l] = true
				lines = append(lines, l)
			}
		}
	}
	return lines
}

// foundList is the text that lists the installations found, one line each, then what to do
// about those that cannot be taken over.
//
// Args:
//
//	found: the installations.
//
// Returns:
//
//	The text.
func foundList(found []detect.Install) string {
	var lines []string
	for _, i := range found {
		lines = append(lines, "• "+foundLine(i))
	}
	if advice := foundAdvice(found); len(advice) > 0 {
		lines = append(lines, "")
		lines = append(lines, advice...)
	}
	return strings.Join(lines, "\n")
}

// offerFound shows the installations found and asks what to do: take one over and upgrade
// it, install a new one beside them anyway (an install only, confirmed apart), or stop.
//
// Args:
//
//	ctx: the context, to cancel.
//	f: the flags.
//	found: the installations found (at least one).
//	alongside: a new installation beside them may be offered (install, not upgrade).
//
// Returns:
//
//	The state of the installation taken over (saved), nil when the person chose to install
//	beside them.
//
// Errors:
//
//	ErrAborted when the person stops; why it cannot go on unattended, or when none can be
//	taken over for an upgrade.
func offerFound(ctx context.Context, f Flags, found []detect.Install, alongside bool) (*state.State, error) {
	var adoptable []detect.Install
	for _, i := range found {
		if i.Adoptable() {
			adoptable = append(adoptable, i)
		}
	}
	if !alongside && len(adoptable) == 0 {
		ui.Warn(i18n.T("detect.found") + "\n" + foundList(found))
		return nil, errors.New(i18n.T("detect.cannotAdopt"))
	}
	if ui.Unattended {
		ui.Warn(i18n.T("detect.found") + "\n" + foundList(found))
		// only upgrade --yes takes one over unattended, and only when it is the only one
		if alongside || len(adoptable) != 1 {
			return nil, errors.New(i18n.T("detect.unattended"))
		}
		return adopt(ctx, adoptable[0], false)
	}
	// the version the installer installs : one found that runs it already is taken over
	// without an upgrade, and said so (zero when it cannot be known : an upgrade then)
	latest, _ := targetVersion(ctx, f)
	allCurrent := len(adoptable) > 0
	for _, i := range adoptable {
		if !current(i, latest) {
			allCurrent = false
		}
	}
	for {
		title := i18n.T("detect.found")
		if len(found) == 1 && current(found[0], latest) {
			title = i18n.T("detect.foundCurrent", "version", found[0].Version)
		}
		help := title + "\n\n" + foundList(found) + "\n\n"
		switch {
		case allCurrent:
			help += i18n.T("detect.foundHelpCurrent")
		case len(adoptable) > 0:
			help += i18n.T("detect.foundHelp")
		default:
			help += i18n.T("detect.foundHelpNone")
		}
		var opts []ui.Option
		def := "stop"
		for n, i := range found {
			// one that cannot be taken over is not an option : the list above says why
			if !i.Adoptable() {
				continue
			}
			if def == "stop" {
				def = "adopt:" + strconv.Itoa(n)
			}
			label, hint := i18n.T("detect.adopt", "what", describe(i)), i18n.T("detect.adoptHint")
			if current(i, latest) {
				label, hint = i18n.T("detect.adoptCurrent", "what", describe(i)), i18n.T("detect.adoptCurrentHint")
			}
			opts = append(opts, ui.Option{Label: label, Value: "adopt:" + strconv.Itoa(n), Hint: hint})
		}
		if alongside {
			opts = append(opts, ui.Option{Label: i18n.T("detect.alongside"), Value: "alongside", Hint: i18n.T("detect.alongsideHint")})
		}
		opts = append(opts, ui.Option{Label: i18n.T("detect.stop"), Value: "stop", Hint: i18n.T("detect.stopHint")})
		ui.Explain(help)
		v, err := ui.Select(i18n.T("detect.choose"), opts, def)
		if errors.Is(err, ui.ErrBack) {
			continue
		}
		if err != nil {
			return nil, err
		}
		switch {
		case v == "stop":
			return nil, ui.ErrAborted
		case v == "alongside":
			ui.Explain(i18n.T("detect.alongsideHelp"))
			ok, err := ui.Confirm(i18n.T("detect.alongsideConfirm"), i18n.T("detect.alongsideGo"), i18n.T("app.cancel"), false)
			if errors.Is(err, ui.ErrBack) || err == nil && !ok {
				continue
			}
			return nil, err
		case strings.HasPrefix(v, "adopt:"):
			n, _ := strconv.Atoi(strings.TrimPrefix(v, "adopt:"))
			st, err := adopt(ctx, found[n], true)
			if errors.Is(err, ui.ErrBack) {
				continue
			}
			return st, err
		}
	}
}

// adopt takes an installation over: what the installer will remember of it, confirmed, then
// installer.json written (and, on Kubernetes, the release's values file).
//
// Args:
//
//	ctx: the context, to cancel.
//	i: the installation.
//	ask: ask to confirm (false: upgrade --yes).
//
// Returns:
//
//	Its state, saved.
//
// Errors:
//
//	ErrBack when the person declines (back to the list), or when the state cannot be saved.
func adopt(ctx context.Context, i detect.Install, ask bool) (*state.State, error) {
	st := i.State()
	row := func(k, v string) string { return ui.Row(i18n.T("review."+k), v, 15) }
	lines := []string{row("version", st.Version), row("role", strings.Split(describe(i), " · ")[1])}
	if i.Database != nil {
		lines = append(lines, row("runner", i.Database.RunnerName))
	}
	switch st.Mode {
	case state.Kubernetes:
		lines = append(lines, row("engine", i18n.T("install.modeKubernetesShort")), row("cluster", st.Namespace+" / "+st.Release))
	case state.Native:
		lines = append(lines, row("engine", i18n.T("install.modeNativeShort")), row("folder", st.Dir), row("name", st.Name), row("port", strconv.Itoa(st.Port)))
	default:
		lines = append(lines, row("engine", i18n.T("runtime."+st.Runtime)), row("folder", st.Dir), row("name", compose.Project(st)))
		// a builder has no port on the host
		if st.Role != compose.RoleBuilder {
			lines = append(lines, row("port", strconv.Itoa(st.Port)))
		}
	}
	help := i18n.T("detect.adoptReview", "file", state.Path()) + "\n\n" + strings.Join(lines, "\n")
	switch {
	case st.Mode == state.Compose && st.Role == compose.RoleController:
		help += "\n\n" + i18n.T("detect.adoptCompose")
	case st.Mode == state.Compose && st.DatabaseMode:
		help += "\n\n" + i18n.T("detect.adoptDatabaseRunner")
	case st.Mode == state.Compose && st.Role == compose.RoleBuilder:
		help += "\n\n" + i18n.T("detect.adoptBuilder")
	case st.Mode == state.Compose:
		help += "\n\n" + i18n.T("detect.adoptRunner")
	case st.Mode == state.Kubernetes:
		help += "\n\n" + i18n.T("detect.adoptKube")
	case st.Mode == state.Native:
		help += "\n\n" + i18n.T("detect.adoptNative")
	}
	if ask {
		ui.Explain(help)
		ok, err := ui.Confirm(i18n.T("detect.adoptConfirm"), i18n.T("detect.adoptGo"), i18n.T("app.cancel"), true)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, ui.ErrBack
		}
	} else {
		ui.Muted(help)
	}
	if st.Mode == state.Kubernetes {
		if err := kubeAdopt(ctx, st); err != nil {
			return nil, err
		}
	}
	if err := st.Save(); err != nil {
		return nil, err
	}
	ui.Done(i18n.T("detect.adopted", "file", state.Path()))
	return st, nil
}

// statusFound lists, under the status, the installations found that the installer does not
// manage (all of them when it manages none).
//
// Args:
//
//	ctx: the context, to cancel.
//	st: the installation the installer manages, nil when none.
//
// Returns:
//
//	How many were listed.
func statusFound(ctx context.Context, st *state.State) int {
	var others []detect.Install
	for _, i := range detectFind(ctx) {
		if !i.Manages(st) {
			others = append(others, i)
		}
	}
	if len(others) == 0 {
		return 0
	}
	if st != nil {
		ui.Blank()
	}
	ui.Heading(i18n.T("detect.unmanagedTitle"))
	takeable := false
	for _, i := range others {
		ui.Line("• " + foundLine(i))
		if i.Adoptable() {
			takeable = true
		}
	}
	if advice := foundAdvice(others); len(advice) > 0 {
		ui.Blank()
		for _, l := range advice {
			ui.Muted(l)
		}
	}
	if takeable && st == nil {
		ui.Blank()
		ui.Muted(i18n.T("detect.statusAdopt"))
	}
	return len(others)
}
