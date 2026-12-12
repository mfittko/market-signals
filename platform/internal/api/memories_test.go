package api

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestMemories(t *testing.T) {
	hs, _ := setup(t)
	url := hs.URL + "/api/v1/memories"
	check := func(body string, status int, want string) {
		t.Helper()
		method := "POST"
		if body == "" {
			method = "GET"
		}
		code, got := call(t, method, url, "", body, nil)
		var expected map[string]any
		if json.Unmarshal([]byte(want), &expected) != nil || code != status || !reflect.DeepEqual(got, expected) {
			t.Fatalf("%s: %d %v want %d %v", body, code, got, status, expected)
		}
	}
	check("", 200, `{"ok":true,"memories":[],"archivedCount":0}`)
	check(`{"action":"save","content":" a  b ","source":"chat","weight":null}`, 200,
		`{"ok":true,"memory":{"id":1,"content":"a b","weight":3,"source":"manual"}}`)
	check(`{"action":"edit","id":" 1 ","content":" a\nbb "}`, 200, `{"ok":true,"id":1,"content":"a bb"}`)
	check(`{"action":"reweight","id":true,"weight":"5e0"}`, 200, `{"ok":true,"id":1,"weight":5}`)
	for bad, message := range map[string]string{
		`{}`:                                         "id required",
		`{"action":"edit","id":1.1}`:                 "id required",
		`{"action":"edit","id":0}`:                   "id required",
		`{"action":"edit","id":1,"content":42}`:      "content must be 1-500 chars",
		`{"action":"archive","id":2}`:                "unknown memory",
		`{"id":1,"action":"bad"}`:                    "unknown action",
		`{"action":"reweight","id":1}`:               "weight must be an integer 1-5",
		`{"action":"reweight","id":1,"weight":2.5}`:  "weight must be an integer 1-5",
		`{"action":"archive","id":[true]}`:           "id required",
		`{"action":"archive","id":"1_0"}`:            "id required",
		`{"action":"archive","id":"0x1p0"}`:          "id required",
		`{"action":"archive","id":"+0x1"}`:           "id required",
		`{"action":"archive","id":[1,2]}`:            "id required",
		`{"action":"save","content":"x","weight":0}`: "weight must be an integer 1-5",
		`{"action":"save","content":"x"}{}`:          "invalid JSON",
	} {
		check(bad, 400, `{"ok":false,"error":"`+message+`"}`)
	}
	check(strings.Repeat("x", 65537), 413, `{"ok":false,"error":"body too large"}`)
	code, list := call(t, "GET", url, "", "", nil)
	rows := list["memories"].([]any)
	if code != 200 || len(rows) != 1 || list["archivedCount"] != 0.0 || list["ok"] != true {
		t.Fatal(code, list)
	}
	row := rows[0].(map[string]any)
	for _, field := range []string{"created_at", "updated_at"} {
		if _, err := time.Parse("2006-01-02T15:04:05.000Z", row[field].(string)); err != nil {
			t.Fatal(err)
		}
		delete(row, field)
	}
	if !reflect.DeepEqual(row, map[string]any{"id": 1.0, "content": "a bb", "source": "manual", "archived": 0.0, "weight": 5.0}) {
		t.Fatal(row)
	}
	check(`{"action":"archive","id":"0x1"}`, 200, `{"ok":true,"id":1,"archived":true}`)
	check("", 200, `{"ok":true,"memories":[],"archivedCount":1}`)
	check(`{"action":"save","content":"x","weight":["4"]}`, 200,
		`{"ok":true,"memory":{"id":2,"content":"x","weight":4,"source":"manual"}}`)
	check(`{"action":"save","content":"y"}`, 200,
		`{"ok":true,"memory":{"id":3,"content":"y","weight":3,"source":"manual"}}`)
	check(`{"action":"reweight","id":"0b11","weight":"\ufeff0o3"}`, 200, `{"ok":true,"id":3,"weight":3}`)
}
