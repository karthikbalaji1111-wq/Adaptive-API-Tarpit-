package main

import "testing"

func TestPoolConfigDefaults(t *testing.T) {
	cfg, err := poolConfig("postgres://tarpit@db:5432/tarpit?sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.MaxConns != 20 {
		t.Errorf("max conns = %d, want 20", cfg.MaxConns)
	}
	params := cfg.ConnConfig.RuntimeParams
	if params["application_name"] != "tarpit-control" || params["idle_in_transaction_session_timeout"] != "60s" {
		t.Errorf("runtime params = %v", params)
	}
}

func TestPoolConfigKeepsWhatTheURLSets(t *testing.T) {
	cfg, err := poolConfig("postgres://tarpit@db:5432/tarpit?pool_max_conns=50&application_name=ops&idle_in_transaction_session_timeout=5s")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.MaxConns != 50 {
		t.Errorf("max conns = %d, want 50 from the URL", cfg.MaxConns)
	}
	params := cfg.ConnConfig.RuntimeParams
	if params["application_name"] != "ops" || params["idle_in_transaction_session_timeout"] != "5s" {
		t.Errorf("runtime params = %v", params)
	}
	if _, err := poolConfig("::not a url"); err == nil {
		t.Error("a bad URL should fail")
	}
}
