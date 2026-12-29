package testutil

import (
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// PostgresAnswers is what a FakePostgres answers. Rows are keyed by the name
// in the query's /* faultbox:name */ comment; values are strings, integers
// and booleans.
type PostgresAnswers struct {
	Rows map[string][][]any
	// Codes and messages of errors: at login, and by query.
	LoginError  [2]string
	QueryErrors map[string][2]string
	Silent      bool // accepts connections and never answers
}

// FakePostgres speaks enough of PostgreSQL's protocol, without TLS and
// passwords, for the checks of internal/pgmon. What the queries mean is tested
// against real servers, in that package's TestLive tests.
type FakePostgres struct {
	URL string // of a healthy monitoring user

	mu      sync.Mutex
	answers PostgresAnswers
	logins  int
	queries []string
}

// NewFakePostgres starts a server that answers like a healthy one with 12 of
// 100 connections in use.
func NewFakePostgres(t *testing.T) *FakePostgres {
	t.Helper()
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f := &FakePostgres{URL: "postgres://faultbox:hunter2@" + ln.Addr().String() + "/postgres?sslmode=disable", answers: HealthyPostgres()}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go f.serve(c)
		}
	}()
	return f
}

// HealthyPostgres returns the answers a FakePostgres starts with.
func HealthyPostgres() PostgresAnswers {
	started := time.Now().Add(-50 * time.Hour).UnixMilli()
	return PostgresAnswers{QueryErrors: map[string][2]string{}, Rows: map[string][][]any{
		"server":   {{"17.12 (Debian 17.12-0+deb13u1)", started, false, 100, true}},
		"activity": {{12, 2, 9, 1, 1500, 2500, 0}},
		"clients":  {{"shop", "laravel", "shop", 10}, {"reports", "metabase", "shop", 2}},
		"counters": {{"shop", 1000, 10, 9000, 1000, 0, 0, 0}, {"postgres", 50, 0, 100, 0, 0, 0, 0}},
		"sizes":    {{"shop", 5 << 30}, {"postgres", 8 << 20}},
	}}
}

// Answer changes what the server answers from now on.
func (f *FakePostgres) Answer(change func(*PostgresAnswers)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change(&f.answers)
}

// Logins is how many connections were made.
func (f *FakePostgres) Logins() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.logins
}

// Queries lists the names of the queries received since the last call.
func (f *FakePostgres) Queries() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := f.queries
	f.queries = nil
	return out
}

var postgresQueryName = regexp.MustCompile(`/\* faultbox:(\w+) \*/`)

func (f *FakePostgres) serve(c net.Conn) {
	defer func() { _ = c.Close() }()
	_ = c.SetDeadline(time.Now().Add(time.Minute))
	if _, err := readPostgres(c); err != nil { // the startup message
		return
	}
	f.mu.Lock()
	f.logins++
	silent, failure := f.answers.Silent, f.answers.LoginError
	f.mu.Unlock()
	if silent {
		_, _ = io.Copy(io.Discard, c)
		return
	}
	if failure[0] != "" {
		_, _ = c.Write(postgresError("FATAL", failure))
		return
	}
	ready := postgresMessage('Z', []byte{'I'})
	_, _ = c.Write(append(postgresMessage('R', []byte{0, 0, 0, 0}), ready...))
	for {
		var kind [1]byte
		if _, err := io.ReadFull(c, kind[:]); err != nil {
			return
		}
		body, err := readPostgres(c)
		if err != nil || kind[0] != 'Q' { // X says goodbye; nothing else is expected
			return
		}
		_, _ = c.Write(append(f.answer(string(body)), ready...))
	}
}

func (f *FakePostgres) answer(query string) []byte {
	name := ""
	if m := postgresQueryName.FindStringSubmatch(query); m != nil {
		name = m[1]
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if name == "" {
		return postgresMessage('I', nil) // the driver's own, such as a ping
	}
	f.queries = append(f.queries, name)
	if e, ok := f.answers.QueryErrors[name]; ok {
		return postgresError("ERROR", e)
	}
	return postgresRows(slices.Clone(f.answers.Rows[name]))
}

func postgresRows(rows [][]any) []byte {
	var out []byte
	if len(rows) > 0 {
		head := binary.BigEndian.AppendUint16(nil, uint16(len(rows[0]))) //nolint:gosec // G115: a few columns
		for _, v := range rows[0] {
			oid := uint32(20) // int8
			switch v.(type) {
			case string:
				oid = 25
			case bool:
				oid = 16
			}
			head = append(head, "c\x00\x00\x00\x00\x00\x00\x00"...) // name, table, column
			head = binary.BigEndian.AppendUint32(head, oid)
			head = append(head, 0, 8, 0xff, 0xff, 0xff, 0xff, 0, 0) // size, modifier, text format
		}
		out = postgresMessage('T', head)
	}
	for _, row := range rows {
		data := binary.BigEndian.AppendUint16(nil, uint16(len(row))) //nolint:gosec // G115: a few columns
		for _, v := range row {
			s := fmt.Sprint(v)
			if b, ok := v.(bool); ok {
				s = map[bool]string{true: "t", false: "f"}[b]
			}
			data = binary.BigEndian.AppendUint32(data, uint32(len(s))) //nolint:gosec // G115: short values
			data = append(data, s...)
		}
		out = append(out, postgresMessage('D', data)...)
	}
	return append(out, postgresMessage('C', []byte("SELECT\x00"))...)
}

func postgresError(severity string, e [2]string) []byte {
	return postgresMessage('E', []byte("S"+severity+"\x00V"+severity+"\x00C"+e[0]+"\x00M"+strings.ReplaceAll(e[1], "\x00", "")+"\x00\x00"))
}

func postgresMessage(kind byte, body []byte) []byte {
	return append(binary.BigEndian.AppendUint32([]byte{kind}, uint32(len(body)+4)), body...) //nolint:gosec // G115: short messages
}

func readPostgres(r io.Reader) ([]byte, error) {
	var size [4]byte
	if _, err := io.ReadFull(r, size[:]); err != nil {
		return nil, err
	}
	n := binary.BigEndian.Uint32(size[:])
	if n < 4 || n > 1<<20 {
		return nil, fmt.Errorf("message of %d bytes", n)
	}
	body := make([]byte, n-4)
	_, err := io.ReadFull(r, body)
	return body, err
}
