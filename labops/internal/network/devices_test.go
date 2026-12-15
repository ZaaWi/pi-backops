package network

import (
	"strings"
	"testing"
)

func TestClientMerge(t *testing.T) {
	mac := "02:00:00:00:00:FA"
	area := map[string]any{"ts": 100, "clients": []any{map[string]any{"mac": strings.ToLower(mac), "conn_type": "Wired", "up_kbps": 1000}, map[string]any{"online": false}}}
	input := map[string]any{"clients": area}
	clients, err := Clients(input, 110, map[string]KnownDevice{mac: {Name: "office"}})
	if err != nil || len(clients) != 1 || !clients[0].Trusted || clients[0].FriendlyName != "office" || *clients[0].Mbps != 1 || !clients[0].RandomizedMAC {
		t.Fatal("online snapshot not merged")
	}
	if _, e := Clients(input, 500, nil); e == nil {
		t.Fatal("stale data accepted")
	}
	area["count"] = 4
	if _, e := Clients(input, 110, nil); e == nil {
		t.Fatal("partial data accepted")
	}
}
