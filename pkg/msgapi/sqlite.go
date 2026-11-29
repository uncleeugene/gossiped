package msgapi

import (
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/askovpen/gossiped/pkg/config"
	"github.com/askovpen/gossiped/pkg/types"
	"github.com/askovpen/gossiped/pkg/utils"
)

// The SQLite message base format (FTN message base in SQLite, format 1.x),
// written by the motoss tosser. The tosser creates the base and its areas;
// gossiped reads messages, keeps the reader's position and flags, and
// saves new messages for the tosser to export.
const (
	sqliteApplicationID = 0x46544E42 // "FTNB"
	sqliteFormatMajor   = 1

	sqliteFlagRead = 0x01

	// FTS-0001 attributes.
	attrPrivate = 0x0001
	attrLocal   = 0x0100
)

// SQLiteBase is an open message base file shared by its areas.
type SQLiteBase struct {
	db   *gorm.DB
	Path string
}

// SQLite is one area of a SQLite message base.
type SQLite struct {
	base     *SQLiteBase
	id       int64
	AreaName string
	AreaType EchoAreaType
	Chrs     string

	ids      []int64
	messages []MessageListItem
}

type sqliteArea struct {
	ID             int64   `gorm:"column:id"`
	Tag            string  `gorm:"column:tag"`
	Kind           string  `gorm:"column:kind"`
	DefaultCharset *string `gorm:"column:default_charset"`
}

func (sqliteArea) TableName() string { return "areas" }

type sqliteMessage struct {
	ID         int64   `gorm:"column:id;primaryKey"`
	AreaID     int64   `gorm:"column:area_id"`
	FromName   []byte  `gorm:"column:from_name"`
	ToName     []byte  `gorm:"column:to_name"`
	Subject    []byte  `gorm:"column:subject"`
	OrigAddr   *string `gorm:"column:orig_addr"`
	DestAddr   *string `gorm:"column:dest_addr"`
	WrittenAt  *int64  `gorm:"column:written_at"`
	TZOffset   *int    `gorm:"column:tz_offset"`
	ArrivedAt  int64   `gorm:"column:arrived_at"`
	Attr       int64   `gorm:"column:attr"`
	Text       []byte  `gorm:"column:text"`
	Charset    *string `gorm:"column:charset"`
	MsgID      *string `gorm:"column:msgid"`
	Reply      *string `gorm:"column:reply"`
	ReplyToID  *int64  `gorm:"column:reply_to_id"`
	State      string  `gorm:"column:state"`
	FromLink   *string `gorm:"column:from_link"`
	OrigArea   *string `gorm:"column:orig_area"`
	Reason     *string `gorm:"column:reason"`
	ExportedAt *int64  `gorm:"column:exported_at"`
}

func (sqliteMessage) TableName() string { return "messages" }

// OpenSQLiteBase opens a message base written by the tosser. It refuses
// files that are not message bases or have a newer major format.
func OpenSQLiteBase(path string) (*SQLiteBase, error) {
	q := url.Values{}
	q.Add("_pragma", "foreign_keys(1)")
	q.Add("_pragma", "busy_timeout(5000)")
	q.Set("_txlock", "immediate") // the tosser may write at the same time
	u := url.URL{Scheme: "file", Opaque: (&url.URL{Path: path}).EscapedPath(), RawQuery: q.Encode()}
	db, err := gorm.Open(sqlite.Open(u.String()), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent), SkipDefaultTransaction: true})
	if err != nil {
		return nil, err
	}
	var appID, version int64
	db.Raw("PRAGMA application_id").Scan(&appID)
	db.Raw("PRAGMA user_version").Scan(&version)
	if appID != sqliteApplicationID {
		closeDB(db)
		return nil, fmt.Errorf("%s is not an FTN message base", path)
	}
	if version > sqliteFormatMajor {
		closeDB(db)
		return nil, fmt.Errorf("%s has message base format %d; this gossiped knows %d", path, version, sqliteFormatMajor)
	}
	return &SQLiteBase{db: db, Path: path}, nil
}

func closeDB(db *gorm.DB) {
	if s, err := db.DB(); err == nil {
		s.Close()
	}
}

// Close closes the base.
func (b *SQLiteBase) Close() { closeDB(b.db) }

// Areas returns the areas of the base in the tosser's order.
func (b *SQLiteBase) Areas() ([]*SQLite, error) {
	var rows []sqliteArea
	if err := b.db.Order("id").Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]*SQLite, 0, len(rows))
	for _, r := range rows {
		a := &SQLite{base: b, id: r.ID, AreaName: r.Tag, AreaType: sqliteKind(r.Kind)}
		if r.DefaultCharset != nil {
			a.Chrs = *r.DefaultCharset
		}
		out = append(out, a)
	}
	return out, nil
}

func sqliteKind(k string) EchoAreaType {
	switch k {
	case "netmail":
		return EchoAreaTypeNetmail
	case "echo":
		return EchoAreaTypeEcho
	case "bad":
		return EchoAreaTypeBad
	case "dupe":
		return EchoAreaTypeDupe
	}
	return EchoAreaTypeLocal
}

// reader is whose last-read position and flags are kept.
func reader() string { return config.Config.Username }

// refresh reloads the message list when the tosser (or another program)
// has changed the area: a different count or a different newest message.
func (s *SQLite) refresh() {
	var stat struct {
		N    int64
		Last int64
	}
	s.base.db.Raw("SELECT count(*) AS n, coalesce(max(id), 0) AS last FROM messages WHERE area_id = ?", s.id).Scan(&stat)
	if s.ids != nil && int(stat.N) == len(s.ids) && (stat.N == 0 || stat.Last == s.ids[len(s.ids)-1]) {
		return
	}
	s.ids = []int64{}
	s.messages = nil
	s.base.db.Table("messages").Where("area_id = ?", s.id).Order("id").Pluck("id", &s.ids)
}

func (s *SQLite) position(id int64) uint32 {
	i := sort.Search(len(s.ids), func(i int) bool { return s.ids[i] >= id })
	if i < len(s.ids) && s.ids[i] == id {
		return uint32(i + 1)
	}
	return 0
}

// Init prepares the area.
func (s *SQLite) Init() { s.refresh() }

// GetCount returns the number of messages.
func (s *SQLite) GetCount() uint32 {
	s.refresh()
	return uint32(len(s.ids))
}

// GetLast returns the position of the reader's last-read message.
func (s *SQLite) GetLast() uint32 {
	s.refresh()
	var last int64
	s.base.db.Table("lastread").Select("last_id").Where("reader = ? AND area_id = ?", reader(), s.id).Scan(&last)
	if last == 0 {
		return 0
	}
	// The message may have been deleted: count those up to it.
	return uint32(sort.Search(len(s.ids), func(i int) bool { return s.ids[i] > last }))
}

// SetLast records the reader's position and marks the message read.
func (s *SQLite) SetLast(pos uint32) {
	s.refresh()
	if len(s.ids) == 0 {
		return
	}
	if pos == 0 {
		pos = 1
	}
	if int(pos) > len(s.ids) {
		pos = uint32(len(s.ids))
	}
	id := s.ids[pos-1]
	s.base.db.Exec(`INSERT INTO lastread (reader, area_id, last_id, high_id) VALUES (?, ?, ?, ?)
		ON CONFLICT (reader, area_id) DO UPDATE SET last_id = excluded.last_id, high_id = max(high_id, excluded.high_id)`,
		reader(), s.id, id, id)
	s.base.db.Exec(`INSERT INTO message_flags (reader, message_id, flags, read_at) VALUES (?, ?, ?, ?)
		ON CONFLICT (reader, message_id) DO UPDATE SET flags = flags | ?, read_at = coalesce(read_at, excluded.read_at)`,
		reader(), id, sqliteFlagRead, time.Now().Unix(), sqliteFlagRead)
}

func (s *SQLite) charset(row *string) string {
	if row != nil && *row != "" {
		return *row
	}
	if s.Chrs != "" {
		return strings.Split(s.Chrs, " ")[0]
	}
	return strings.Split(config.Config.Chrs.Default, " ")[0]
}

// writtenAt is the date as the author's clock showed it: written_at in the
// author's time zone (TZUTC) when known.
func writtenAt(at *int64, tz *int) time.Time {
	if at == nil {
		return time.Time{}
	}
	t := time.Unix(*at, 0).UTC()
	if tz != nil {
		t = t.In(time.FixedZone("", *tz*60))
	}
	return t
}

// GetMsg returns the message at a position (1-based).
func (s *SQLite) GetMsg(pos uint32) (*Message, error) {
	s.refresh()
	if len(s.ids) == 0 {
		return nil, nil
	}
	if pos == 0 {
		pos = 1
	}
	if int(pos) > len(s.ids) {
		return nil, errors.New("no such message")
	}
	var r sqliteMessage
	if err := s.base.db.Take(&r, s.ids[pos-1]).Error; err != nil {
		return nil, err
	}
	var ap AreaPrimitive = s
	m := &Message{
		Area: s.AreaName, AreaObject: &ap, MsgNum: pos, MaxNum: uint32(len(s.ids)),
		DateWritten: writtenAt(r.WrittenAt, r.TZOffset),
		DateArrived: time.Unix(r.ArrivedAt, 0),
		Attrs:       sqliteAttrs(uint16(r.Attr)),
		From:        string(r.FromName), To: string(r.ToName), Subject: string(r.Subject),
		Body: string(r.Text),
	}
	if r.OrigAddr != nil {
		m.FromAddr = types.AddrFromString(*r.OrigAddr)
	}
	if r.DestAddr != nil && s.AreaType == EchoAreaTypeNetmail {
		m.ToAddr = types.AddrFromString(*r.DestAddr)
	}
	if r.ReplyToID != nil {
		m.ReplyTo = s.position(*r.ReplyToID)
	}
	var replies []int64
	s.base.db.Table("messages").Where("reply_to_id = ?", r.ID).Order("id").Pluck("id", &replies)
	for _, id := range replies {
		if p := s.position(id); p != 0 {
			m.Replies = append(m.Replies, p)
		}
	}
	if err := m.ParseRaw(); err != nil {
		return nil, err
	}
	return m, nil
}

// sqliteAttrs names the FTS-0001 attribute bits, as for *.MSG bases.
func sqliteAttrs(a uint16) (attrs []string) {
	names := []string{
		"Pvt", "Cra", "Rcv", "Snt",
		"Att", "Trs", "", "K/s",
		"Loc", "Hld", "", "Frq",
		"Rrq", "", "Arq", "",
	}
	for i := 0; a > 0; i, a = i+1, a>>1 {
		if a&1 > 0 && names[i] != "" {
			attrs = append(attrs, names[i])
		}
	}
	return
}

// GetMessages returns the message list of the area.
func (s *SQLite) GetMessages() *[]MessageListItem {
	s.refresh()
	if s.messages != nil || len(s.ids) == 0 {
		return &s.messages
	}
	var rows []sqliteMessage
	s.base.db.Select("id", "from_name", "to_name", "subject", "written_at", "tz_offset", "charset").
		Where("area_id = ?", s.id).Order("id").Find(&rows)
	s.messages = make([]MessageListItem, 0, len(rows))
	for i, r := range rows {
		cs := s.charset(r.Charset)
		s.messages = append(s.messages, MessageListItem{
			MsgNum:      uint32(i + 1),
			From:        utils.DecodeCharmap(string(r.FromName), cs),
			To:          utils.DecodeCharmap(string(r.ToName), cs),
			Subject:     utils.DecodeCharmap(string(r.Subject), cs),
			DateWritten: writtenAt(r.WrittenAt, r.TZOffset),
		})
	}
	return &s.messages
}

// kludgeOrder puts the kludges of a new message in the usual order.
var kludgeOrder = []string{"INTL", "FMPT", "TOPT", "MSGID:", "REPLY:", "PID:", "CHRS:", "TZUTC:"}

// SaveMsg stores a message written here for the tosser to export (state
// "local"), as the message base format specifies.
func (s *SQLite) SaveMsg(tm *Message) error {
	tm.Encode()
	var text strings.Builder
	done := map[string]bool{}
	write := func(k string) {
		if v, ok := tm.Kludges[k]; ok && !done[k] {
			text.WriteString("\x01" + k + " " + v + "\x0d")
			done[k] = true
		}
	}
	for _, k := range kludgeOrder {
		write(k)
	}
	var rest []string
	for k := range tm.Kludges {
		if !done[k] {
			rest = append(rest, k)
		}
	}
	sort.Strings(rest)
	for _, k := range rest {
		write(k)
	}
	text.WriteString(tm.Body)

	_, offset := tm.DateWritten.Zone()
	tz := offset / 60
	written := tm.DateWritten.Unix()
	r := sqliteMessage{
		AreaID: s.id, FromName: []byte(tm.From), ToName: []byte(tm.To), Subject: []byte(tm.Subject),
		WrittenAt: &written, TZOffset: &tz, ArrivedAt: time.Now().Unix(),
		Attr: attrLocal, Text: []byte(text.String()), State: "local",
	}
	if tm.FromAddr != nil {
		a := tm.FromAddr.String()
		r.OrigAddr = &a
	}
	if s.AreaType == EchoAreaTypeNetmail {
		r.Attr |= attrPrivate
		if tm.ToAddr != nil {
			a := tm.ToAddr.String()
			r.DestAddr = &a
		}
	}
	if v := strings.TrimSpace(tm.Kludges["CHRS:"]); v != "" {
		cs := strings.ToUpper(strings.Fields(v)[0])
		r.Charset = &cs
	}
	if v := strings.TrimSpace(tm.Kludges["MSGID:"]); v != "" {
		r.MsgID = &v
	}
	if v := strings.TrimSpace(tm.Kludges["REPLY:"]); v != "" {
		r.Reply = &v
	}
	err := s.base.db.Transaction(func(tx *gorm.DB) error {
		if r.Reply != nil {
			var parent int64
			tx.Table("messages").Select("id").Where("area_id = ? AND msgid = ?", s.id, *r.Reply).Order("id").Limit(1).Scan(&parent)
			if parent != 0 {
				r.ReplyToID = &parent
			}
		}
		if err := tx.Create(&r).Error; err != nil {
			return err
		}
		if r.MsgID != nil {
			return tx.Table("messages").Where("area_id = ? AND reply = ? AND reply_to_id IS NULL AND id <> ?", s.id, *r.MsgID, r.ID).
				Update("reply_to_id", r.ID).Error
		}
		return nil
	})
	s.messages = nil
	s.refresh()
	return err
}

// DelMsg deletes the message at a position.
func (s *SQLite) DelMsg(pos uint32) error {
	s.refresh()
	if pos == 0 || int(pos) > len(s.ids) {
		return errors.New("no such message")
	}
	if err := s.base.db.Exec("DELETE FROM messages WHERE id = ?", s.ids[pos-1]).Error; err != nil {
		return err
	}
	s.ids = nil
	s.refresh()
	return nil
}

// GetName returns the area tag.
func (s *SQLite) GetName() string { return s.AreaName }

// GetMsgType returns the base type.
func (s *SQLite) GetMsgType() EchoAreaMsgType { return EchoAreaMsgTypeSQLite }

// GetType returns the area type.
func (s *SQLite) GetType() EchoAreaType { return s.AreaType }

// SetChrs overrides the area's charset (from gossiped's configuration).
func (s *SQLite) SetChrs(c string) { s.Chrs = c }

// GetChrs returns the area's charset.
func (s *SQLite) GetChrs() string { return s.Chrs }

// sqliteOpen is the GORM dialector for a path (used by tests).
func sqliteOpen(path string) gorm.Dialector { return sqlite.Open(path) }
