package areasconfig

import (
	"github.com/askovpen/gossiped/pkg/msgapi"
)

// sqliteConfigRead takes the areas from a SQLite message base written by
// the motoss tosser: the base itself lists them.
func sqliteConfigRead(path string) error {
	base, err := msgapi.OpenSQLiteBase(path)
	if err != nil {
		return err
	}
	areas, err := base.Areas()
	if err != nil {
		return err
	}
	for _, a := range areas {
		msgapi.Areas = append(msgapi.Areas, a)
	}
	return nil
}
