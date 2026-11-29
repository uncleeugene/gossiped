package msgapi

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/askovpen/gossiped/pkg/config"
	"github.com/askovpen/gossiped/pkg/types"
	. "github.com/franela/goblin"
	"golang.org/x/text/encoding/charmap"
	"gorm.io/gorm"
)

func cp866(s string) []byte {
	b, _ := charmap.CodePage866.NewEncoder().Bytes([]byte(s))
	return b
}

// newSQLiteTestBase builds a base as the tosser would: the spec's schema,
// two areas and a few messages like real echomail.
func newSQLiteTestBase(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "msgbase.sqlite")
	ddl, err := os.ReadFile("testdata/sqlite-msgbase-1.0.sql")
	if err != nil {
		t.Fatal(err)
	}
	b, err := OpenSQLiteBase(path)
	if err == nil {
		b.Close()
		t.Fatal("an empty file was taken for a message base")
	}
	db, err := gorm.Open(sqliteOpen(path), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	defer closeDB(db)
	for _, q := range []string{"PRAGMA journal_mode = WAL", "PRAGMA foreign_keys = ON", string(ddl),
		"PRAGMA application_id = 1179930178", "PRAGMA user_version = 1",
		"INSERT INTO areas (id, tag, kind, default_charset, created_at) VALUES (1, 'NETMAIL', 'netmail', NULL, 0), (2, '2.5083.INFO', 'echo', 'CP866', 0), (3, 'RU.HOME', 'echo', NULL, 0)",
	} {
		if err := db.Exec(q).Error; err != nil {
			t.Fatal(err)
		}
	}
	tz := 180
	written := time.Date(2026, 11, 27, 9, 0, 0, 0, time.UTC).Unix()
	msgs := []sqliteMessage{
		// RU.HOME: CHRS kludge, TZUTC, a Latin H for the Cyrillic one and a real 0x8D.
		{ID: 10, AreaID: 3, FromName: cp866("Вася"), ToName: []byte("All"), Subject: cp866("Привет"),
			OrigAddr: strp("2:5020/1042"), WrittenAt: &written, TZOffset: &tz, ArrivedAt: written, MsgID: strp("2:5020/1042 00000001"),
			Text: append(append([]byte("\x01MSGID: 2:5020/1042 00000001\r\x01CHRS: CP866 2\r\x01TZUTC: 0300\r"), cp866("He это... Но это\r")...),
				[]byte("--- x\r * Origin: o (2:5020/1042)\rSEEN-BY: 5020/1042 5083/85\r\x01PATH: 5020/1042\r")...),
			Charset: strp("CP866"), State: "received", Attr: 0},
		{ID: 11, AreaID: 3, FromName: []byte("Petya"), ToName: cp866("Вася"), Subject: cp866("Re: Привет"),
			OrigAddr: strp("2:5083/444"), WrittenAt: &written, ArrivedAt: written, Reply: strp("2:5020/1042 00000001"), ReplyToID: i64p(10),
			Text: []byte("\x01MSGID: 2:5083/444 00000002\r\x01REPLY: 2:5020/1042 00000001\r\x01CHRS: CP866 2\rhi\r"), Charset: strp("CP866"), State: "received"},
		// 2.5083.INFO: no CHRS, CP866 box drawing, CR LF lines: decoded with the area's charset.
		{ID: 20, AreaID: 2, FromName: []byte("Robot"), ToName: []byte("All"), Subject: []byte("Nodelist"), OrigAddr: strp("2:5083/1"),
			WrittenAt: &written, ArrivedAt: written, Text: []byte("\x01MSGID: 2:5083/1 1\r\n\xba \x8e\xe2\xe7\xf1\xe2\r\n--- ParToss\r * Origin: W (2:5083/1)\r"), State: "received"},
		// Netmail to us from a point, private and received.
		{ID: 30, AreaID: 1, FromName: []byte("Point"), ToName: []byte("Sysop"), Subject: []byte("hi"), OrigAddr: strp("2:5083/85.1"),
			DestAddr: strp("2:5083/85"), WrittenAt: &written, ArrivedAt: written, Attr: 0x0001 | 0x0004,
			Text: []byte("\x01INTL 2:5083/85 2:5083/85\r\x01FMPT 1\r\x01MSGID: 2:5083/85.1 3\rhello\r"), State: "received"},
	}
	if err := db.Create(&msgs).Error; err != nil {
		t.Fatal(err)
	}
	return path
}

func strp(s string) *string { return &s }
func i64p(i int64) *int64   { return &i }

func sqliteAreas(t *testing.T, path string) (*SQLiteBase, map[string]*SQLite) {
	b, err := OpenSQLiteBase(path)
	if err != nil {
		t.Fatal(err)
	}
	areas, err := b.Areas()
	if err != nil {
		t.Fatal(err)
	}
	m := map[string]*SQLite{}
	Areas = Areas[:0]
	for _, a := range areas {
		m[a.AreaName] = a
		Areas = append(Areas, a)
	}
	return b, m
}

func TestSQLite(t *testing.T) {
	config.Config.Chrs.Default = "LATIN-1 2"
	config.Config.Username = "Eugene Erokhin"
	path := newSQLiteTestBase(t)
	base, areas := sqliteAreas(t, path)
	defer base.Close()
	g := Goblin(t)

	g.Describe("SQLite message base: reading", func() {
		g.It("lists the areas of the base with their types", func() {
			g.Assert(len(areas)).Equal(3)
			g.Assert(areas["NETMAIL"].GetType()).Equal(EchoAreaTypeNetmail)
			g.Assert(areas["RU.HOME"].GetType()).Equal(EchoAreaTypeEcho)
			g.Assert(areas["RU.HOME"].GetMsgType()).Equal(EchoAreaMsgTypeSQLite)
			g.Assert(areas["2.5083.INFO"].GetChrs()).Equal("CP866")
		})
		g.It("decodes a message by its CHRS kludge, keeping every letter", func() {
			m, err := areas["RU.HOME"].GetMsg(1)
			g.Assert(err).IsNil()
			g.Assert(m.From).Equal("Вася")
			g.Assert(m.Subject).Equal("Привет")
			g.Assert(strings.Contains(m.Body, "He это... Но это")).IsTrue() // Latin H stays, 0x8D is Н
			g.Assert(m.FromAddr.String()).Equal("2:5020/1042")
			g.Assert(m.DateWritten.Format("02 Jan 06 15:04 -0700")).Equal("27 Nov 26 12:00 +0300")
			g.Assert(m.MaxNum).Equal(uint32(2))
			g.Assert(m.Replies).Equal([]uint32{2})
		})
		g.It("links a reply to its original by position", func() {
			m, _ := areas["RU.HOME"].GetMsg(2)
			g.Assert(m.ReplyTo).Equal(uint32(1))
			g.Assert(m.To).Equal("Вася")
		})
		g.It("decodes a message without CHRS with the area's charset", func() {
			m, _ := areas["2.5083.INFO"].GetMsg(1)
			g.Assert(strings.Contains(m.Body, "║ Отчёт")).IsTrue()
		})
		g.It("gives netmail its addresses and attributes", func() {
			m, _ := areas["NETMAIL"].GetMsg(1)
			g.Assert(m.FromAddr.String()).Equal("2:5083/85.1")
			g.Assert(m.ToAddr.String()).Equal("2:5083/85")
			g.Assert(m.Attrs).Equal([]string{"Pvt", "Rcv"})
		})
		g.It("lists messages with decoded names", func() {
			l := *areas["RU.HOME"].GetMessages()
			g.Assert(len(l)).Equal(2)
			g.Assert(l[0].Subject).Equal("Привет")
			g.Assert(l[1].MsgNum).Equal(uint32(2))
		})
		g.It("handles an empty area", func() {
			g.Assert(areas["RU.HOME"].GetCount()).Equal(uint32(2))
			e := &SQLite{base: base, id: 99, AreaName: "EMPTY"}
			g.Assert(e.GetCount()).Equal(uint32(0))
			m, err := e.GetMsg(1)
			g.Assert(m == nil && err == nil).IsTrue()
			g.Assert(len(*e.GetMessages())).Equal(0)
		})
	})

	g.Describe("SQLite message base: reading position", func() {
		g.It("keeps the last-read position per reader and marks messages read", func() {
			a := areas["RU.HOME"]
			g.Assert(a.GetLast()).Equal(uint32(0))
			a.SetLast(2)
			g.Assert(a.GetLast()).Equal(uint32(2))
			a.SetLast(1)
			var high, flags int64
			base.db.Raw("SELECT high_id FROM lastread WHERE reader = ? AND area_id = 3", "Eugene Erokhin").Scan(&high)
			base.db.Raw("SELECT flags FROM message_flags WHERE reader = ? AND message_id = 11", "Eugene Erokhin").Scan(&flags)
			g.Assert(high).Equal(int64(11))
			g.Assert(flags & sqliteFlagRead).Equal(int64(1))
			g.Assert(AreaHasUnreadMessages(&Areas[2])).IsTrue() // count - last still counts by position
		})
	})

	g.Describe("SQLite message base: writing", func() {
		g.It("saves a reply as a local message for the tosser, encoded in the area charset", func() {
			a := areas["RU.HOME"]
			a.SetChrs("CP866 2")
			orig, _ := a.GetMsg(1)
			var ap AreaPrimitive = a
			m := &Message{AreaObject: &ap, From: "Евгений", To: orig.From, Subject: "Re: " + orig.Subject,
				FromAddr: types.AddrFromString("2:5083/85"), Kludges: map[string]string{
					"CHRS:": "CP866 2", "PID:": "gossiped", "REPLY:": orig.Kludges["MSGID:"]},
				Body: "Ответ\n--- gossiped\n * Origin: Jazz Station (2:5083/85)"}
			g.Assert(a.SaveMsg(m.MakeBody())).IsNil()
			g.Assert(a.GetCount()).Equal(uint32(3))

			var r sqliteMessage
			base.db.Where("area_id = 3").Order("id desc").Take(&r)
			g.Assert(r.State).Equal("local")
			g.Assert(r.Attr).Equal(int64(attrLocal))
			g.Assert(*r.Charset).Equal("CP866")
			g.Assert(r.FromName).Equal(cp866("Евгений"))
			g.Assert(*r.ReplyToID).Equal(int64(10))
			g.Assert(*r.Reply).Equal("2:5020/1042 00000001")
			g.Assert(strings.HasPrefix(string(r.Text), "\x01MSGID: 2:5083/85 ")).IsTrue()
			g.Assert(strings.Contains(string(r.Text), "\x01REPLY: 2:5020/1042 00000001\r\x01PID: gossiped\r\x01CHRS: CP866 2\r\x01TZUTC: ")).IsTrue()
			g.Assert(strings.Contains(string(r.Text), string(cp866("Ответ\r--- gossiped\r")))).IsTrue()

			back, _ := a.GetMsg(3)
			g.Assert(back.From).Equal("Евгений")
			g.Assert(back.ReplyTo).Equal(uint32(1))
			first, _ := a.GetMsg(1)
			g.Assert(first.Replies).Equal([]uint32{2, 3})
		})
		g.It("saves netmail with its destination, private", func() {
			a := areas["NETMAIL"]
			var ap AreaPrimitive = a
			m := &Message{AreaObject: &ap, From: "Sysop", To: "Point", Subject: "re",
				FromAddr: types.AddrFromString("2:5083/85"), ToAddr: types.AddrFromString("2:5083/85.1"),
				Kludges: map[string]string{"CHRS:": "LATIN-1 2"}, Body: "ok"}
			g.Assert(a.SaveMsg(m.MakeBody())).IsNil()
			var r sqliteMessage
			base.db.Where("area_id = 1").Order("id desc").Take(&r)
			g.Assert(*r.DestAddr).Equal("2:5083/85.1")
			g.Assert(r.Attr).Equal(int64(attrLocal | attrPrivate))
			g.Assert(strings.HasPrefix(string(r.Text), "\x01INTL 2:5083/85 2:5083/85\r\x01TOPT 1\r\x01MSGID: ")).IsTrue()
		})
		g.It("deletes a message and sees changes made by the tosser", func() {
			a := areas["RU.HOME"]
			g.Assert(a.DelMsg(3)).IsNil()
			g.Assert(a.GetCount()).Equal(uint32(2))
			// The tosser adds a message while the area is open.
			base.db.Exec("INSERT INTO messages (area_id, from_name, to_name, subject, arrived_at, text) VALUES (3, x'41', x'42', x'43', 0, x'0d')")
			g.Assert(a.GetCount()).Equal(uint32(3))
			g.Assert(len(*a.GetMessages())).Equal(3)
		})
	})
}

func TestSQLiteRefusesOtherFiles(t *testing.T) {
	path := newSQLiteTestBase(t)
	db, _ := gorm.Open(sqliteOpen(path), &gorm.Config{})
	db.Exec("PRAGMA user_version = 2")
	closeDB(db)
	if _, err := OpenSQLiteBase(path); err == nil || !strings.Contains(err.Error(), "format 2") {
		t.Errorf("newer format: %v", err)
	}
}
