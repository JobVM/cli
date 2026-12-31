// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package provider

// The ConsoleDB port: the database of the console. It stores items by key and lists them
// by a group and a time. It knows nothing about jobs. Firestore, DynamoDB,
// D1, SQLite and Postgres can all do these operations, so do not add one
// without a change of the design.

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// KindConsoleDB is the component kind of the console database. The name of a
// component is the scheme of its address, and its factory is a
// ConsoleDBFactory.
const KindConsoleDB Kind = "consoledb"

// The limits that each backend has. A caller must keep them.
const (
	DBMaxValue = 300 << 10 // bytes of DBItem.Value
	DBMaxKey   = 200       // characters of a key and of a group
	DBMaxKeys  = 200       // keys of one Get
	DBMaxList  = 1000      // items of one List
)

// ErrDBInput tells that a caller broke a limit of the port.
var ErrDBInput = errors.New("console database: bad input")

// ErrDBDenied tells that the database refused the identity of the controller
// (wrapped). A new role can need some minutes to work.
var ErrDBDenied = errors.New("console database: no permission")

// DBItem is one item.
type DBItem struct {
	// Key has parts of [A-Za-z0-9._-] with "/" between them.
	Key   string
	Value []byte
	// Group and At make the item visible for List. Group "": List never
	// returns the item. At has milliseconds.
	Group string
	At    time.Time
	// Expires is the time after which no reader gets the item, and the
	// backend deletes it. Zero: never.
	Expires time.Time
	// Version is the version that Get and List gave. For Put it is the
	// version that must be stored; "" means that the key must not exist.
	Version string
}

// DBList asks for the items of a group with From <= At < To, sorted by At and
// then by Key. A zero From or To is no limit.
type DBList struct {
	Group    string
	From, To time.Time
	Limit    int // 1 to DBMaxList; 0: DBMaxList
	// Cursor is DBPage.Next of the page before; "": the first page.
	Cursor string
}

// DBPage is one page of a list. Next "" tells that it is the last one.
type DBPage struct {
	Items []DBItem
	Next  string
	// Read is the number of the items that the backend read, also the expired
	// ones that are not in Items: a cloud bills them. 0: the number of Items.
	Read int
}

// ConsoleDB stores the data of the console.
type ConsoleDB interface {
	// Get returns the items by key. A key with no item is not in the map.
	Get(ctx context.Context, keys []string) (map[string]DBItem, error)
	// Put writes an item when the stored version is it.Version, and returns
	// the new version. Else it returns ErrStateConflict (wrapped). An
	// expired item that is still stored can count as existing: a caller does
	// not use a key again after its expiry.
	Put(ctx context.Context, it DBItem) (version string, err error)
	// Add adds to the numbers of a key in one step, also when the key does not
	// exist, and returns the new sums of these numbers. A key of Add is not a
	// key of Get or Put. The names have [a-z]{1,20}.
	Add(ctx context.Context, key string, n map[string]int64, expires time.Time) (map[string]int64, error)
	// List can miss a write of the last seconds.
	List(ctx context.Context, q DBList) (DBPage, error)
}

// DBPruner is the part of a ConsoleDB with no own delete by age. The
// controller calls it from the janitor. It deletes at most max items.
type DBPruner interface {
	DeleteExpired(ctx context.Context, now time.Time, max int) (int, error)
}

// ConsoleDBFactory opens the database of an address, for example
// "sqlite:///var/lib/jobvm/console.db". It refuses parts of the address that
// it does not know. An address never has a secret.
type ConsoleDBFactory func(ctx context.Context, address *url.URL) (ConsoleDB, error)

// ConsoleDBNone is the address that turns the database off.
const ConsoleDBNone = "none"

// OpenConsoleDB opens the database of an address with the registered
// backends. "" and "none" give nil: the console has no database.
func OpenConsoleDB(ctx context.Context, address string) (ConsoleDB, error) {
	if address == "" || address == ConsoleDBNone {
		return nil, nil
	}
	u, err := url.Parse(address)
	if err != nil || u.Scheme == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return nil, fmt.Errorf("%w: the address must be SCHEME://PLACE with no user, query or fragment", ErrDBInput)
	}
	f, err := Lookup(KindConsoleDB, u.Scheme)
	if err != nil {
		return nil, err
	}
	return f.(ConsoleDBFactory)(ctx, u)
}

var (
	dbKeyRE  = regexp.MustCompile(`^[A-Za-z0-9._-]+(/[A-Za-z0-9._-]+)*$`)
	dbNameRE = regexp.MustCompile(`^[a-z]{1,20}$`)
)

func dbKeyOK(k string) bool {
	if len(k) > DBMaxKey || !dbKeyRE.MatchString(k) {
		return false
	}
	for _, seg := range strings.Split(k, "/") {
		if seg == "." || seg == ".." {
			return false
		}
	}
	return true
}

// CheckDBKeys checks the keys of a Get. Each backend calls it first.
func CheckDBKeys(keys []string) error {
	if len(keys) > DBMaxKeys {
		return fmt.Errorf("%w: %d keys, the limit is %d", ErrDBInput, len(keys), DBMaxKeys)
	}
	for _, k := range keys {
		if !dbKeyOK(k) {
			return fmt.Errorf("%w: key %.80q", ErrDBInput, k)
		}
	}
	return nil
}

// CheckDBItem checks the item of a Put.
func CheckDBItem(it DBItem) error {
	switch {
	case !dbKeyOK(it.Key):
		return fmt.Errorf("%w: key %.80q", ErrDBInput, it.Key)
	case it.Group != "" && !dbKeyOK(it.Group):
		return fmt.Errorf("%w: group %.80q", ErrDBInput, it.Group)
	case it.Group != "" && it.At.UnixMilli() < 0:
		return fmt.Errorf("%w: %s has a group and no time", ErrDBInput, it.Key)
	case len(it.Value) > DBMaxValue:
		return fmt.Errorf("%w: the value of %s has %d bytes, the limit is %d", ErrDBInput, it.Key, len(it.Value), DBMaxValue)
	}
	return nil
}

// CheckDBAdd checks the input of an Add.
func CheckDBAdd(key string, n map[string]int64) error {
	if !dbKeyOK(key) || len(n) == 0 {
		return fmt.Errorf("%w: add to %.80q", ErrDBInput, key)
	}
	for k := range n {
		if !dbNameRE.MatchString(k) {
			return fmt.Errorf("%w: number %.40q", ErrDBInput, k)
		}
	}
	return nil
}

// CheckDBList checks a list and returns it with its limit.
func CheckDBList(q DBList) (DBList, error) {
	if !dbKeyOK(q.Group) || q.Limit < 0 || q.Limit > DBMaxList {
		return q, fmt.Errorf("%w: list of %.80q with the limit %d", ErrDBInput, q.Group, q.Limit)
	}
	if q.Limit == 0 {
		q.Limit = DBMaxList
	}
	return q, nil
}

var dbEnvRE = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// ConsoleDBPrefix is the first part of each key of an install: its environment
// and a short hash of its place and its name. So two installs can use one
// database, also with the same environment.
func ConsoleDBPrefix(env, project, region, install string) string {
	sum := sha256.Sum256([]byte(project + "/" + region + "/" + cmp.Or(install, DefaultInstall)))
	return dbEnvRE.ReplaceAllString(cmp.Or(env, "production"), "-") + "." + hex.EncodeToString(sum[:4])
}
