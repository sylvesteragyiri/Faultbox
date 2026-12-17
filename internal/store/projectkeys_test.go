package store

import "testing"

// A lookup that read the database before a project changed must not store
// its answer after the change: the old key would keep working.
func TestProjectKeysDropAnswersReadBeforeAChange(t *testing.T) {
	var k projectKeys
	hash := []byte("hash")
	if _, _, ok := k.get(hash); ok {
		t.Fatal("an empty cache found a project")
	}
	_, gen, _ := k.get(hash)
	k.forget() // the key is rotated while the lookup reads the old row
	k.put(hash, Project{ID: 1}, gen)
	if _, _, ok := k.get(hash); ok {
		t.Error("an answer read before the change was kept")
	}

	_, gen, _ = k.get(hash)
	k.put(hash, Project{ID: 1, Environments: []string{"production"}}, gen)
	if p, _, ok := k.get(hash); !ok || p.ID != 1 {
		t.Errorf("get = %+v, %v", p, ok)
	}
	k.forget()
	if _, _, ok := k.get(hash); ok {
		t.Error("forget kept a project")
	}
}

func TestProjectKeysStayBounded(t *testing.T) {
	var k projectKeys
	_, gen, _ := k.get(nil)
	for i := range maxProjectKeys + 1 {
		k.put([]byte{byte(i), byte(i >> 8), byte(i >> 16)}, Project{ID: int64(i)}, gen)
	}
	if n := len(k.byHash); n > maxProjectKeys {
		t.Errorf("%d keys remembered, more than %d", n, maxProjectKeys)
	}
}
