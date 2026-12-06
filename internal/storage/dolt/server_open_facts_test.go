package dolt

import (
	"context"
	"testing"
)

// The direct-connect shortcut must report prior existence, even on an init
// open. Otherwise the caller skips project identity verification or grants
// fresh-bootstrap healing authority over pre-existing data (GH#4637/#5042).
func TestOpenServerConnectionCreationFacts(t *testing.T) {
	skipIfNoServer(t)
	ctx := context.Background()
	cfg := &Config{
		ServerHost:      "127.0.0.1",
		ServerPort:      testServerPort,
		ServerUser:      "root",
		Database:        uniqueTestDBName(t),
		CreateIfMissing: true,
	}

	db, _, facts, err := openServerConnection(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if !facts.created || facts.alreadyExisted || facts.bootstrapHeal == nil {
		t.Errorf("first-use facts = %+v, want creation with fresh-bootstrap authority", facts)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name     string
		create   bool
		readOnly bool
	}{
		{name: "normal"},
		{name: "init existing", create: true},
		{name: "read only", readOnly: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg.CreateIfMissing, cfg.ReadOnly = tc.create, tc.readOnly
			pool, _, facts, err := openServerConnection(ctx, cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer pool.Close()
			if facts.created || !facts.alreadyExisted || facts.bootstrapHeal != nil {
				t.Fatalf("existing database facts = %+v, want prior existence without healing authority", facts)
			}
			if err := pool.PingContext(ctx); err != nil {
				t.Fatalf("returned pool was closed: %v", err)
			}
		})
	}
}
