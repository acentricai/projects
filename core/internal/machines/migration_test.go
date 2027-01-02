package machines

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"os"
	"path/filepath"
	"testing"
	"testing/fstest"

	"github.com/acentricai/projects/core/internal/accounts"
	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/hosts"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/places"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/store/storetest"
	"github.com/acentricai/projects/core/internal/team"
)

func previousMachines(t *testing.T) store.Schema {
	t.Helper()
	data, err := files.ReadFile("schema/001.sql")
	check(t, err)
	return store.Schema{Module: Schema.Module, Files: fstest.MapFS{"schema/001.sql": {Data: data}}}
}

// Neither an enrolled Host nor the sandbox provider has to be reachable to upgrade.
func TestPlaceMigration(t *testing.T) {
	ctx, dir := t.Context(), storetest.Dir(t)
	schemas := []store.Schema{events.Schema, accounts.Schema, team.Schema, hosts.Schema}
	old, err := store.Open(ctx, dir, append(schemas, previousMachines(t))...)
	check(t, err)
	registry, err := hosts.New(old, storetest.Dir(t))
	check(t, err)
	key, _, err := ed25519.GenerateKey(nil)
	check(t, err)
	credential := rand.Text()
	machine := id.New[id.Machine]()
	var manager team.Subject
	var host id.Host
	check(t, old.Write(ctx, func(tx *store.Tx) (err error) {
		host, err = registry.Register(tx, key)
		if err != nil {
			return err
		}
		account := id.New[id.Account]()
		if _, err = tx.Exec(`INSERT INTO accounts(id,provider,name,created) VALUES(?,'scripted','Test',1)`, account); err != nil {
			return err
		}
		manager, err = team.New(events.New()).CreateProject(tx, team.NewProject{
			Name: "One", Manager: team.NewMember{Machine: machine, Choice: accounts.Choice{Account: account, Model: "m"}},
		})
		if err != nil {
			return err
		}
		if _, err = tx.Exec(`INSERT INTO machines(id,host,project,hostname,command_holds) VALUES(?,?,?,'main',1)`, machine, host, manager.Project); err != nil {
			return err
		}
		if _, err = tx.Exec(`UPDATE machine_defaults SET boat_name='saved',boat_key=?`, credential); err != nil {
			return err
		}
		_, err = tx.Exec(`INSERT INTO machines(id,state,token,started,snapshot,script,size) VALUES('pending','provisioning','create-key',17,'harness-project','echo test','small');
INSERT INTO machines(id,state,token,environment,host,restart_step,stop_id,resume_after,restart_issue) VALUES
 ('idle','attached','sleep-key','box','idle-host','','',0,'stop_failed'),
 ('first','restarting','first-key','first-box','first-host','inspect','',0,''),
 ('stopped','restarting','stop-key','stop-box','stop-host','resume','operation',0,''),
 ('verify','restarting','verify-key','verify-box','verify-host','verify','operation',23,'resume_unconfirmed');
INSERT INTO templates(project,pending,body) VALUES
 ('project',0,'{"state":"ready","active":true,"SnapshotID":"artifact","revision":4}'),
 ('draft',1,'{"state":"saving","busy":true,"Token":"key","Builder":"builder","SnapshotID":""}'),
 ('queued',1,'{"state":"queued","busy":true}'),
 ('clear',1,'{"state":"clearing","busy":true,"active":true,"SnapshotID":"old"}'),
 ('cleanup',1,'{"state":"cleaning","busy":true}');`)
		return err
	}))
	check(t, old.Close())

	db, err := store.Open(ctx, dir, append(schemas, places.Schema, Schema)...)
	check(t, err)
	check(t, db.Read(ctx, func(tx *store.Tx) error {
		after, err := team.Find(tx, manager.Agent)
		if err != nil {
			return err
		}
		if after != manager {
			t.Error("Manager or assigned Machine changed")
		}
		var boat, personal string
		if err := tx.QueryRow(`SELECT id FROM places WHERE provider='boat' AND name='Boat' AND owner='saved' AND credential=?`, credential).Scan(&boat); err != nil {
			return err
		}
		if err := tx.QueryRow(`SELECT id FROM places WHERE provider='personal' AND machine=? AND host=? AND credential=''`, machine, host).Scan(&personal); err != nil {
			return err
		}
		for _, p := range []string{boat, personal} {
			if _, err := id.Parse[id.Place](p); err != nil {
				return err
			}
		}
		expect := func(q string, args ...any) {
			t.Helper()
			var ok bool
			if err := tx.QueryRow(q, args...).Scan(&ok); err != nil || !ok {
				t.Errorf("migration check %s: %v, %v", q, ok, err)
			}
		}
		expect(`SELECT count(*)=2 FROM places`)
		expect(`SELECT count(*)=0 FROM sqlite_schema WHERE name='machine_defaults'`)
		expect(`SELECT count(*)=1 FROM hosts WHERE id=? AND public_key=?`, host, key)
		expect(`SELECT count(*)=1 FROM machines WHERE id=? AND place=? AND host=? AND project=? AND token IS NULL AND environment IS NULL AND command_holds=1`, machine, personal, host, manager.Project)
		expect(`SELECT count(*)=5 FROM machines WHERE place=? AND folder=''`, boat)
		expect(`SELECT count(*)=1 FROM machines WHERE id='pending' AND token='create-key' AND state='provisioning' AND started=17 AND snapshot='harness-project' AND environment IS NULL AND script='echo test' AND size='small'`)
		expect(`SELECT count(*)=1 FROM machines WHERE id='idle' AND host='idle-host' AND token='sleep-key' AND environment='box' AND restart_issue='stop_failed'`)
		expect(`SELECT count(*)=1 FROM machines WHERE id='first' AND state='restarting' AND restart_step=''`)
		expect(`SELECT count(*)=1 FROM machines WHERE id='stopped' AND state='restarting' AND restart_step->>'Step'='resume' AND restart_step->>'Stop'='operation'`)
		expect(`SELECT count(*)=1 FROM machines WHERE id='verify' AND restart_step->>'Step'='verify' AND restart_step->>'After'=23 AND restart_step->'Unconfirmed'='true'`)
		expect(`SELECT count(*)=1 FROM templates WHERE place=? AND project='project' AND body->>'Name'='harness-project' AND body->>'SnapshotID' IS NULL AND body->>'revision'=4`, boat)
		expect(`SELECT count(*)=2 FROM templates WHERE pending AND place=? AND body->>'state'='building'`, boat)
		expect(`SELECT count(*)=1 FROM templates WHERE project='draft' AND body->>'Builder'='builder' AND body->>'Token'='key' AND body->>'Name'=''`)
		expect(`SELECT count(*)=1 FROM templates WHERE project='clear' AND body->>'state'='clearing' AND body->>'Name'='harness-clear'`)
		expect(`SELECT count(*)=1 FROM templates WHERE project='cleanup' AND body->>'state'='cleaning'`)
		return nil
	}))
	check(t, db.Close())
	data, err := os.ReadFile(filepath.Join(dir, "core.db"))
	check(t, err)
	if n := bytes.Count(data, []byte(credential)); n != 1 {
		t.Fatalf("found %d copies of the saved credential, want 1", n)
	}
}

// A server-managed credential may be absent, but its Machines and templates
// must still find their account. An unused installation needs no such place.
func TestPlaceMigrationAccounts(t *testing.T) {
	for _, tc := range []struct {
		name, seed          string
		accounts, computers int
	}{
		{"new", `SELECT 1`, 0, 0},
		{"computers only", `INSERT INTO machines(id,host) VALUES('one','a'),('two','b')`, 0, 2},
		{"saved key", `UPDATE machine_defaults SET boat_key='test'`, 1, 0},
		{"server sandbox", `INSERT INTO machines(id,token,state) VALUES('one','token','reserved')`, 1, 0},
		{"server template", `INSERT INTO templates(project,pending,body) VALUES('one',0,'{"state":"idle"}')`, 1, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, dir := t.Context(), storetest.Dir(t)
			old, err := store.Open(ctx, dir, previousMachines(t))
			check(t, err)
			check(t, old.Write(ctx, func(tx *store.Tx) error { _, err := tx.Exec(tc.seed); return err }))
			check(t, old.Close())
			db, err := store.Open(ctx, dir, places.Schema, Schema)
			check(t, err)
			defer db.Close()
			var accounts, computers int
			check(t, db.Read(ctx, func(tx *store.Tx) error {
				return tx.QueryRow(`SELECT count(*) FILTER(WHERE provider='boat'),count(*) FILTER(WHERE provider='personal') FROM places`).Scan(&accounts, &computers)
			}))
			if accounts != tc.accounts || computers != tc.computers {
				t.Fatalf("got %d accounts, %d computers", accounts, computers)
			}
		})
	}
}
