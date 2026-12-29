package tsmon

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/sylvesteragyiri/faultbox/internal/store"
)

// These tests need a throwaway Typesense server: they create keys and a
// collection. Set FAULTBOX_TEST_TYPESENSE_URL and
// FAULTBOX_TEST_TYPESENSE_ADMIN_KEY to run them, as CI does.

type liveServer struct {
	t     *testing.T
	admin *client
}

func live(t *testing.T) *liveServer {
	t.Helper()
	address, key := os.Getenv("FAULTBOX_TEST_TYPESENSE_URL"), os.Getenv("FAULTBOX_TEST_TYPESENSE_ADMIN_KEY")
	if address == "" {
		t.Skip("FAULTBOX_TEST_TYPESENSE_URL is not set")
	}
	l, err := NewLogin(address, key)
	if err != nil {
		t.Fatal(err)
	}
	return &liveServer{t: t, admin: newClient(l)}
}

func (s *liveServer) call(method, path, body string) (int, string) {
	s.t.Helper()
	resp, err := s.admin.do(s.t.Context(), method, path, body, s.admin.login.Key)
	if err != nil {
		s.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		s.t.Fatal(err)
	}
	return resp.StatusCode, string(b)
}

// key creates an API key and returns a login with it.
func (s *liveServer) key(collection string, actions ...string) Login {
	s.t.Helper()
	body, err := json.Marshal(map[string]any{"description": "test", "actions": actions, "collections": []string{collection}})
	if err != nil {
		s.t.Fatal(err)
	}
	status, answer := s.call(http.MethodPost, "/keys", string(body))
	var created struct {
		Value string `json:"value"`
	}
	if err := json.Unmarshal([]byte(answer), &created); err != nil || status != http.StatusCreated || created.Value == "" {
		s.t.Fatalf("create a key: %d, %v", status, err)
	}
	return Login{URL: s.admin.login.URL, Key: created.Value}
}

var monitoring = []string{"metrics.json:list", "stats.json:list", "debug:list"}

func TestLiveMonitoringKeyIsAccepted(t *testing.T) {
	s := live(t)
	state, err := Verify(t.Context(), s.key("*", monitoring...))
	if err != nil {
		t.Fatal(err)
	}
	if state.Version == "" || state.Role != store.TypesenseLeader || state.Problem != "" || state.MemoryUsed <= 0 || state.MemoryTotal < state.MemoryUsed || state.ProcessMemory <= 0 ||
		state.DiskUsed <= 0 || state.DiskTotal < state.DiskUsed || state.CPUPercent < 0 || state.CPUPercent > 100 || state.SearchRate < 0 || state.WriteRate < 0 || state.QueuedWrites < 0 {
		t.Errorf("state = %+v", state)
	}
}

func TestLiveKeysWithMoreRightsAreRefused(t *testing.T) {
	s := live(t)
	const collection = "faultbox_live"
	s.call(http.MethodDelete, "/collections/"+collection, "")
	if status, answer := s.call(http.MethodPost, "/collections", `{"name":"`+collection+`","fields":[{"name":"title","type":"string"}]}`); status != http.StatusCreated {
		t.Fatalf("create a collection: %d %s", status, answer)
	}
	t.Cleanup(func() {
		if resp, err := http.NewRequest(http.MethodDelete, s.admin.login.URL+"/collections/"+collection, nil); err == nil { //nolint:noctx // the test's context has ended
			resp.Header.Set("X-TYPESENSE-API-KEY", s.admin.login.Key)
			if r, err := s.admin.http.Do(resp); err == nil {
				_ = r.Body.Close()
			}
		}
	})
	if status, answer := s.call(http.MethodPost, "/collections/"+collection+"/documents", `{"id":"1","title":"x"}`); status != http.StatusCreated {
		t.Fatalf("add a document: %d %s", status, answer)
	}
	more := func(actions ...string) []string { return append(slices.Clone(monitoring), actions...) }
	logins := map[string]struct {
		login Login
		want  string
	}{
		"admin":                    {s.admin.login, "everything"},
		"everything":               {s.key("*", "*"), "everything"},
		"list keys":                {s.key("*", more("keys:list")...), "list the API keys"},
		"create keys":              {s.key("*", more("keys:create")...), "create API keys"},
		"list collections":         {s.key("*", more("collections:list")...), "list the collections"},
		"create collections":       {s.key("*", more("collections:create")...), "create collections"},
		"change collections":       {s.key("*", more("collections:update")...), "change collections"},
		"delete collections":       {s.key("*", more("collections:delete")...), "delete collections"},
		"search":                   {s.key("*", more("documents:search")...), "search documents"},
		"search in one collection": {s.key(collection, more("documents:search")...), "search documents"},
		"read":                     {s.key("*", more("documents:get")...), "read documents"},
		"export":                   {s.key("*", more("documents:export")...), "export documents"},
		"add":                      {s.key("*", more("documents:create")...), "add documents"},
		"import":                   {s.key("*", more("documents:import")...), "import documents"},
		"change":                   {s.key("*", more("documents:update")...), "change documents"},
		"delete":                   {s.key("*", more("documents:delete")...), "delete documents"},
	}
	_, before := s.call(http.MethodGet, "/collections", "")
	_, keysBefore := s.call(http.MethodGet, "/keys", "")
	for name, tc := range logins {
		_, err := Verify(t.Context(), tc.login)
		var refused *RightsError
		if !errors.As(err, &refused) || len(refused.Findings) != 1 || !strings.Contains(refused.Findings[0], tc.want) {
			t.Errorf("%s: %v, %+v", name, err, refused)
		}
	}
	// Not even the admin key's attempts changed anything.
	_, after := s.call(http.MethodGet, "/collections", "")
	_, keysAfter := s.call(http.MethodGet, "/keys", "")
	if before != after || keysBefore != keysAfter {
		t.Errorf("the attempts changed something:\n%s\n%s", before, after)
	}
}

func TestLiveKeysWithoutTheRights(t *testing.T) {
	s := live(t)
	for name, l := range map[string]Login{
		"unknown": {URL: s.admin.login.URL, Key: "no-such-key"}, "search only": s.key("*", "documents:search"), "without statistics": s.key("*", "metrics.json:list", "debug:list"),
	} {
		if _, err := Verify(t.Context(), l); !errors.Is(err, errKey) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
