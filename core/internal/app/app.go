package app

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"runtime/debug"
	"time"

	"github.com/acentricai/projects/core/api"
	"github.com/acentricai/projects/core/internal/accounts"
	handlers "github.com/acentricai/projects/core/internal/api"
	"github.com/acentricai/projects/core/internal/automations"
	"github.com/acentricai/projects/core/internal/commands"
	"github.com/acentricai/projects/core/internal/commands/bash"
	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/fault"
	"github.com/acentricai/projects/core/internal/gateway"
	"github.com/acentricai/projects/core/internal/github"
	"github.com/acentricai/projects/core/internal/hosts"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/loop"
	"github.com/acentricai/projects/core/internal/machines"
	"github.com/acentricai/projects/core/internal/messages"
	"github.com/acentricai/projects/core/internal/network"
	"github.com/acentricai/projects/core/internal/places"
	"github.com/acentricai/projects/core/internal/places/boat"
	computer "github.com/acentricai/projects/core/internal/places/personal"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/resources"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
	"github.com/acentricai/projects/core/internal/tools"
	"github.com/acentricai/projects/core/internal/workflows"
)

// Config is what differs between installations.
type Config struct {
	MachineOrigin, HostReleases string
	// Only core-dev supplies a scripted account.
	OpenAccounts func(context.Context, *store.DB, *events.Log, string) (*accounts.Service, error)
	Providers    string // Bundled provider runtimes. Empty installs on first sign-in.
	Inbound      string // Optional loopback IP:port behind Caddy.
	State        string // Private directory with the database and operator.sock.
	Browsers     Browsers
}

// Flags adds what an installation can set.
func (c *Config) Flags(f *flag.FlagSet) {
	f.StringVar(&c.State, "state", "", "private directory for the database and operator.sock")
	f.StringVar(&c.Inbound, "inbound", "", "loopback IP:port for incoming Machine connections")
	f.StringVar(&c.MachineOrigin, "machine-origin", "", "trusted origin for personal Host installers and WebSocket callbacks")
	f.StringVar(&c.HostReleases, "host-releases", "", "directory of verified Host releases")
	c.Browsers.flags(f)
}

const operatorSocket = "operator.sock"

// schemas are in the order in which their tables refer to each other.
var schemas = []store.Schema{events.Schema, accounts.Schema, github.Schema, hosts.Schema, places.Schema, machines.Schema, commands.Schema, network.Schema,
	team.Schema, resources.Schema, loop.Schema, messages.Schema, automations.Schema, gateway.Schema}

// Data is the number of the newest data that this version can work with.
func Data() (int, error) { return store.Data(schemas...) }

// Try makes this version's changes in a copy of the database, and starts nothing.
func Try(ctx context.Context, dir string) error { return store.Try(ctx, dir, schemas...) }

// Run starts Core and returns after ctx ends and everything has stopped.
//
// The order matters: lock and open the database, build the modules from the
// bottom up, settle what the last run left behind, then accept connections and
// start the workers. A module's constructor starts nothing.
func Run(ctx context.Context, c Config) (err error) {
	db, err := store.Open(ctx, c.State, schemas...)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	if err := gateway.Import(ctx, db, c.State); err != nil {
		return err
	}
	log := events.New()
	var ac *accounts.Service
	if c.OpenAccounts != nil {
		ac, err = c.OpenAccounts(ctx, db, log, c.State)
	} else {
		ac, err = accounts.Open(ctx, db, log, c.State, c.Providers)
	}
	if err != nil {
		return err
	}
	defer ac.Close()
	links, err := hosts.New(db, c.State)
	if err != nil {
		return err
	}

	git := github.New(ctx, db, log, github.Production)
	defer git.Close()
	if err := git.Recover(ctx); err != nil {
		return err
	}

	if c.MachineOrigin != "" && (c.Inbound == "" || c.HostReleases == "") {
		return errors.New("machine origin requires inbound and Host releases")
	}
	invitations, err := hosts.NewLinks(links, c.MachineOrigin, c.HostReleases)
	if err != nil {
		return err
	}

	// The key belongs only to Core. Do not pass it on to provider processes.
	key, err := boat.Environment()
	if err != nil {
		return err
	}
	// Deployments place verified Host releases next to the Core binary.
	releases := c.HostReleases
	if releases == "" {
		exe, err := os.Executable()
		if err != nil {
			return err
		}
		releases = filepath.Join(filepath.Dir(exe), "hosts")
	}
	deploy := &hosts.Deployer{Core: links, Dir: releases}
	placeRegistry := &places.Registry{
		Provider: boat.Kind, Name: boat.Name, Sizes: boat.Sizes(),
		Open:       func(key string) places.Service { b := boat.New(key); b.Deploy = deploy; return b },
		Enrollment: computer.Kind, Enrolled: func(m id.Machine, h id.Host) places.Service { return computer.New(m, h, links) },
	}
	ms := machines.New(db, log, links, placeRegistry)
	personal := workflows.Personal{DB: db, Hosts: links, Machines: ms, Links: invitations}
	connections := workflows.Places{DB: db, Log: log, Registry: placeRegistry, Machines: ms, Hosts: links}
	if err := db.Write(ctx, func(tx *store.Tx) error { return placeRegistry.Bootstrap(tx, key) }); err != nil {
		return err
	}
	jobs := commands.New(db, ms)
	group := team.New(log)
	engine, err := loop.New(ctx, db, log, ac)
	if err != nil {
		return err
	}
	engine.IsBoat = ms.IsBoat
	mail, err := messages.Open(ctx, db, log, engine, ms, c.State)
	if err != nil {
		return err
	}
	engine.ToldHuman, engine.Background = messages.ToldHuman, commands.Background
	post := workflows.Mail{DB: db, Log: log, Accounts: ac, Team: group, Loop: engine, Messages: mail,
		Automations: automations.New(db, log, mail, jobs, ms.Ready)}
	members := workflows.Members{Mail: post, Machines: ms}
	if err := post.DecideTopics(ctx); err != nil {
		return err
	}
	native := &tools.Native{DB: db, Jobs: jobs, Bash: bash.New(jobs), Loop: engine, Mail: post, Machines: ms}
	provision := workflows.Provisioning{Log: log, Machines: ms, Loop: engine}
	callbacks := commands.Handlers{
		// Setup already belongs to a project, even before a member can use it.
		Environment: git.CommandEnvironment(func(tx *store.Tx, m id.Machine) (bool, error) {
			project, err := ms.Project(tx, m)
			return project != "", err
		}),
		Activity: work(log),
		Deliver:  native.Deliver,
	}
	registry := tools.New()
	netService := network.New(db, ms, jobs)
	if err := tools.RegisterNetwork(registry, netService); err != nil {
		return err
	}
	callers := tools.Callers{DB: db, Jobs: jobs, Machines: ms}
	if err := tools.RegisterProjects(registry, callers, group); err != nil {
		return err
	}
	catalog := resources.New(db, log, func(tx *store.Tx, p id.Project) (bool, error) {
		manager, err := team.Primary(tx, p, "")
		if err != nil {
			return false, err
		}
		return ms.Ready(tx, manager.Machine)
	})
	if err := tools.RegisterResources(registry, callers, catalog); err != nil {
		return err
	}
	if err := tools.RegisterAccounts(registry, callers, ac, engine); err != nil {
		return err
	}
	if err := tools.RegisterEvents(registry, callers, log); err != nil {
		return err
	}
	if err := tools.RegisterMessages(registry, callers, post); err != nil {
		return err
	}
	if err := tools.RegisterAutomations(registry, callers, post.Automations, c.MachineOrigin); err != nil {
		return err
	}
	if err := tools.RegisterTemplates(registry, callers); err != nil {
		return err
	}
	if err := tools.RegisterMembers(registry, tools.Members{Callers: callers, Work: members}); err != nil {
		return err
	}
	if err := tools.RegisterSubagents(registry, callers, members); err != nil {
		return err
	}
	if err := tools.RegisterTranscripts(registry, callers, engine); err != nil {
		return err
	}
	var browsers *door // Needs the routes first.
	routes, err := handlers.New(
		handlers.Status(api.Status{Version: version(), StartedAt: time.Now().UTC()}),
		handlers.Changes(db, log),
		handlers.Clients(git.DropClient, invitations.DropClient, ac.DropClient),
		handlers.Pairing(func() (api.PairingKey, error) { return browsers.newKey() }),
		handlers.Accounts(db, ac),
		handlers.AccountModels(db, log, ac),
		handlers.AccountReports(db, ac),
		handlers.GitHub(git),
		handlers.Personal(personal, log),
		handlers.Hosts(links),
		handlers.Machines(db, ms),
		handlers.MachineLifecycle(db, ms),
		handlers.MachineRestart(db, ms),
		handlers.Boat(connections),
		handlers.Places(connections),
		handlers.Templates(db, log, ms),
		handlers.Workspace(db, log, ms, team.Primary),
		handlers.Commands(jobs),
		handlers.Projects(db, log, ac, ms, group),
		handlers.ProjectDeletion(members),
		handlers.ProjectGrants(db, ac, group, engine),
		handlers.Owner(db, log, group),
		handlers.Setup(db, log, ac, ms),
		handlers.Resources(catalog),
		handlers.Members(members),
		handlers.Messages(db, log, engine, ms, post),
		handlers.Attachments(mail),
		handlers.Transcript(db, engine),
	)
	if err != nil {
		return err
	}

	operator, err := listen(filepath.Join(c.State, operatorSocket), 0600)
	if err != nil {
		return err
	}
	defer operator.Close()
	if browsers, err = c.Browsers.open(db, routes.Gateway); err != nil {
		return err
	}
	if browsers != nil {
		defer browsers.Close()
	}
	var inbound net.Listener
	if c.Inbound != "" {
		address, _, err := net.SplitHostPort(c.Inbound)
		if err != nil || !net.ParseIP(address).IsLoopback() {
			return errors.New("inbound listener requires a loopback IP and port")
		}
		inbound, err = net.Listen("tcp", c.Inbound)
		if err != nil {
			return err
		}
		defer inbound.Close()
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if err := links.Start(ctx, hosts.Endpoints{Tools: registry.Serve, Network: netService.Serve}); err != nil {
		// A stop can race with the initial registry read after the sockets
		// have been created, before the service starts accepting requests.
		if ctx.Err() != nil && errors.Is(err, ctx.Err()) {
			return nil
		}
		return err
	}
	defer links.Close()
	if err := ms.Start(ctx, machines.Handlers{
		Commands: jobs, Interrupt: jobs.InterruptMachine, Installer: machines.Deployment{Deployer: deploy},
		Finished: provision.Finished, Failed: provision.Failed,
		Setup:     provision.Setup,
		Templates: templateHandlers(git, engine),
	}); err != nil {
		if ctx.Err() != nil && errors.Is(err, ctx.Err()) {
			return nil
		}
		return err
	}
	defer ms.Close()
	git.Run()
	slog.Info("Core is ready", "version", version(), "state", c.State)
	fault.Point("app/ready")
	workers := []func() error{
		func() error { catalog.ServeRevocations(ctx); return nil },
		func() error { log.ObserveMachines(ctx, db, machineSamples(ms), ms.RecordHealth); return nil },
		func() error { return jobs.Run(ctx, callbacks) },
		func() error { post.Automations.Run(ctx); return nil },
		func() error { return engine.Run(ctx, native) },
		func() error { return mail.Run(ctx) },
		func() error { return handlers.Serve(ctx, operator, routes.Operator) },
	}
	if inbound != nil {
		workers = append(workers, func() error { return handlers.ServeInbound(ctx, inbound, personal, post.Automations) })
	}
	if browsers != nil {
		workers = append(workers,
			func() error { return handlers.Serve(ctx, browsers.listener, browsers) },
			func() error { browsers.Run(ctx); return nil })
	}
	return runTogether(cancel, workers)
}

// Stop as a group when any listener or worker ends. Wait for every user of
// the shared services before closing the Hosts or releasing the database.
func runTogether(cancel context.CancelFunc, workers []func() error) error {
	stopped := make(chan error, len(workers))
	for _, run := range workers {
		go func() { defer cancel(); stopped <- run() }()
	}
	var errs []error
	for range workers {
		if err := <-stopped; err != nil && !errors.Is(err, context.Canceled) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// listen replaces the socket of an earlier run. The lock on the state directory
// makes sure that no other Core uses it.
func listen(path string, mode os.FileMode) (net.Listener, error) {
	if info, err := os.Lstat(path); err == nil {
		if info.Mode().Type() != os.ModeSocket {
			return nil, fmt.Errorf("%s exists and is not a socket", path)
		}
		if err := os.Remove(path); err != nil {
			return nil, err
		}
	}
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, mode); err != nil {
		ln.Close()
		return nil, err
	}
	return ln, nil
}

// version is the commit this program was built from.
func version() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "unknown"
	}
	revision, dirty := "development", ""
	for _, s := range info.Settings {
		switch {
		case s.Key == "vcs.revision":
			revision = s.Value[:min(12, len(s.Value))]
		case s.Key == "vcs.modified" && s.Value == "true":
			dirty = "+changes"
		}
	}
	return revision + dirty
}

// A command can outlive a turn. Keep a separate source until the command
// ends, even for an archived member. An automation must not react to its
// own work transitions.
func work(log *events.Log) func(*store.Tx, commands.Status) error {
	return func(tx *store.Tx, st commands.Status) error {
		who, err := team.Find(tx, st.Agent)
		if errors.Is(err, problem.NotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		prefix := "command:"
		if st.Kind == commands.Automation {
			prefix = "automation:"
		}
		return log.SetWork(tx, who.Project, who.Member, prefix+string(st.ID), !st.Done())
	}
}
