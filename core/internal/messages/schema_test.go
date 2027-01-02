package messages

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/acentricai/projects/core/internal/accounts"
	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/hosts"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/loop"
	"github.com/acentricai/projects/core/internal/machines"
	"github.com/acentricai/projects/core/internal/places"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/store/storetest"
	"github.com/acentricai/projects/core/internal/team"
)

// Messages used to count over all projects. What people and agents know as m2 must
// still be that message, and no number may come back.
func TestNumbersFromBefore(t *testing.T) {
	dir := storetest.Dir(t)
	below := []store.Schema{events.Schema, accounts.Schema, hosts.Schema, storetest.Until(t, machines.Schema, 1), places.Schema, team.Schema, loop.Schema}
	before, after := append(slices.Clone(below), storetest.Until(t, Schema, 1)), append(slices.Clone(below), Schema)
	db, err := store.Open(t.Context(), dir, before...)
	check(t, err)
	write := func(db *store.DB, statements ...string) {
		t.Helper()
		check(t, db.Write(t.Context(), func(tx *store.Tx) error {
			for _, s := range statements {
				if _, err := tx.Exec(s); err != nil {
					return fmt.Errorf("%s: %w", s, err)
				}
			}
			return nil
		}))
	}
	message := func(number int, project, to string, reply string) string {
		return fmt.Sprintf(`INSERT INTO messages(number,id,project,member,sender,recipient,delivery,content,reply_to,at,key,digest)
 VALUES(%d,'msg-%d','pr-%s','mb-%s','human','%s','direct','text %d',%s,%d,'k%d',x'01')`, number, number, project, project, to, number, reply, number, number)
	}
	write(db,
		`INSERT INTO accounts(id,provider,name,created) VALUES('a-1','scripted','x',1)`,
		`INSERT INTO projects(id,name,timezone,created) VALUES('pr-a','A','UTC',1),('pr-b','B','UTC',1),('pr-d','D','UTC',1)`,
		`INSERT INTO members(id,project,role,name,creator,machine,account,created) VALUES('mb-a','pr-a','manager','M','human','m-a','a-1',1),('mb-b','pr-b','manager','M','human','m-b','a-1',1),('mb-d','pr-d','manager','M','human','m-d','a-1',1)`,
		`INSERT INTO agents(id,member,model,reasoning,persistent,instructions,cwd,created) VALUES('ag-a','mb-a','m','',0,'','',1)`,
		message(1, "a", "manager", "NULL"), message(2, "b", "manager", "NULL"), message(3, "a", "manager", "1"), message(4, "b", "manager", "NULL"), message(5, "d", "manager", "NULL"),
		`DELETE FROM messages WHERE number>3`,
		`INSERT INTO reads(member,number) VALUES('mb-a',3)`,
		`INSERT INTO deliveries(message,number,agent) VALUES('msg-3',3,'ag-a')`,
		`INSERT INTO attachments(id,project,name,kind,size,message,position,delivery,expires) VALUES
 ('att-1','pr-a','one','file',1,3,0,'msg-3',0),('att-2','pr-a','two','file',2,3,1,'msg-3',0),('att-3','pr-b','unused','file',3,NULL,0,NULL,99),('att-4',NULL,'orphan','file',4,NULL,0,'msg-3',0)`)
	check(t, db.Close())

	// As an upgrade does it: first on a copy, while the previous version goes on.
	trial := storetest.Dir(t)
	data, err := os.ReadFile(filepath.Join(dir, "core.db"))
	check(t, err)
	check(t, os.WriteFile(filepath.Join(trial, "core.db"), data, 0600))
	check(t, store.Try(t.Context(), trial, after...))
	db, err = store.Open(t.Context(), dir, before...)
	check(t, err)
	check(t, db.Close())
	if db, err := store.Open(t.Context(), trial, before...); err == nil {
		db.Close()
		t.Fatal("the previous version opened the changed copy")
	}
	db, err = store.Open(t.Context(), dir, after...)
	check(t, err)
	t.Cleanup(func() { db.Close() })
	rows := func(query string) (out []string) {
		t.Helper()
		check(t, db.Read(t.Context(), func(tx *store.Tx) error {
			r, err := tx.Query(query)
			if err != nil {
				return err
			}
			defer r.Close()
			for r.Next() {
				var s string
				if err := r.Scan(&s); err != nil {
					return err
				}
				out = append(out, s)
			}
			return r.Err()
		}))
		return out
	}
	expect := func(query string, want ...string) {
		t.Helper()
		if got := rows(query); !slices.Equal(got, want) {
			t.Fatalf("%s: got %q, want %q", query, got, want)
		}
	}
	expect(`SELECT concat_ws(' ',project,number,id,content,coalesce(reply_to,'-'),at,key,hex(digest)) FROM messages ORDER BY number`,
		"pr-a 1 msg-1 text 1 - 1 k1 01", "pr-b 2 msg-2 text 2 - 2 k2 01", "pr-a 3 msg-3 text 3 1 3 k3 01")
	expect(`SELECT concat_ws(' ',id,coalesce(project,'-'),name,size,coalesce(message,'-'),position,coalesce(delivery,'-'),expires) FROM attachments ORDER BY id`,
		"att-1 pr-a one 1 msg-3 0 msg-3 0", "att-2 pr-a two 2 msg-3 1 msg-3 0", "att-3 pr-b unused 3 - 0 - 99", "att-4 - orphan 4 - 0 msg-3 0")
	expect(`SELECT number FROM reads`, "3")

	// m4 and m5 are gone, but somebody may remember them, also in a project that has no
	// other messages. A new project starts at the beginning.
	next := func(p id.Project, member id.Member) int64 {
		t.Helper()
		m := Message{ID: id.New[id.Message](), Project: p, Member: member, From: "human", To: "manager", Delivery: team.Direct, Content: "new"}
		check(t, db.Write(t.Context(), func(tx *store.Tx) error { return insert(tx, &m, string(m.ID), []byte{1}) }))
		return m.Number
	}
	write(db, `INSERT INTO projects(id,name,timezone,created) VALUES('pr-c','C','UTC',1)`,
		`INSERT INTO members(id,project,role,name,creator,machine,account,created) VALUES('mb-c','pr-c','manager','M','human','m-c','a-1',1)`)
	got := []int64{next("pr-a", "mb-a"), next("pr-b", "mb-b"), next("pr-c", "mb-c"), next("pr-d", "mb-d"), next("pr-a", "mb-a"), next("pr-c", "mb-c")}
	if !slices.Equal(got, []int64{6, 6, 1, 6, 7, 2}) {
		t.Fatal(got)
	}

	// The new tables refer to each other as the old ones did.
	write(db, `DELETE FROM messages WHERE id='msg-3'`)
	expect(`SELECT concat_ws(' ',id,coalesce(message,'-'),coalesce(delivery,'-')) FROM attachments WHERE id<'att-3' ORDER BY id`, "att-1 - msg-3", "att-2 - msg-3")
	write(db, `DELETE FROM projects WHERE id='pr-a'`)
	expect(`SELECT DISTINCT project FROM messages ORDER BY 1`, "pr-b", "pr-c", "pr-d")
	expect(`SELECT project FROM message_numbers ORDER BY 1`, "pr-b", "pr-c", "pr-d")
}
