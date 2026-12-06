package main

import (
	"bytes"
	"testing"
)

func TestCanon(t *testing.T) {
	cases := map[string]string{
		"2026-12-06 10:00:00":       "2026-12-06 10:00:00",
		"2026-12-06T10:00:00Z":      "2026-12-06 10:00:00",
		"2026-12-06T10:00:00+04:00": "2026-12-06 10:00:00",
		"2026-12-06 10:00":          "2026-12-06 10:00:00",
		"2026-12-06 10:00:00.000":   "2026-12-06 10:00:00",
		"12.50":                     "12.5",
		"12.00":                     "12",
		"0.0":                       "0",
		"120":                       "120",
		"ქეთი":                      "ქეთი",
		"01012345678":               "01012345678", // a personal ID is not a number to trim
	}
	for in, want := range cases {
		if got := canon(in); got != want {
			t.Errorf("canon(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestDecide(t *testing.T) {
	cases := []struct {
		app, php, base string
		hasBase        bool
		want           colChoice
	}{
		{"a", "a", "x", true, keepBoth},
		{"new", "old", "old", true, takeApp}, // only the app changed it
		{"old", "new", "old", true, takePHP}, // only PHP changed it
		{"one", "two", "old", true, clash},   // both changed it
		{"new", "old", "", false, takeApp},   // pre-029 edit: app wins, as before
		{"a", "a", "", false, keepBoth},
	}
	for _, c := range cases {
		if got := decide(c.app, c.php, c.base, c.hasBase); got != c.want {
			t.Errorf("decide(%q,%q,%q,%v) = %v, want %v", c.app, c.php, c.base, c.hasBase, got, c.want)
		}
	}
}

func TestToMySQL(t *testing.T) {
	intNN := colInfo{name: "n", myType: "int"}
	intNull := colInfo{name: "n", myType: "int", nullable: true}
	intDef := colInfo{name: "n", myType: "int", hasDefault: true}
	txt := colInfo{name: "s", myType: "varchar"}
	date := colInfo{name: "d", myType: "date", nullable: true}
	dt := colInfo{name: "d", myType: "datetime"}

	check := func(c colInfo, in any, want any, wantOK bool) {
		t.Helper()
		got, ok := toMySQL(c, in)
		if ok != wantOK || got != want {
			t.Errorf("toMySQL(%s %s, %#v) = %#v,%v want %#v,%v", c.myType, c.name, in, got, ok, want, wantOK)
		}
	}
	check(intNN, nil, "0", true)
	check(intNN, "", "0", true)
	check(intNull, nil, nil, true)
	check(intDef, nil, nil, false) // leave it to MySQL's default
	check(txt, nil, "", true)
	check(txt, "x", "x", true)
	check(date, "2026-12-06T00:00:00Z", "2026-12-06", true)
	check(date, "", nil, true)
	check(dt, "2026-12-06T09:15:00+04:00", "2026-12-06 09:15:00", true)
}

func TestJSONRoundTrip(t *testing.T) {
	in := row{"a": "x", "b": nil, "pw": []byte{0, 1, 0xfe}, "n": "12.50"}
	out := jsonToRow(string(rowToJSON(in)))
	if out["a"] != "x" || out["b"] != nil || out["n"] != "12.50" {
		t.Fatalf("round trip lost values: %#v", out)
	}
	if !bytes.Equal(out["pw"].([]byte), []byte{0, 1, 0xfe}) {
		t.Fatalf("binary lost: %#v", out["pw"])
	}
}

func TestBaseFromJSON(t *testing.T) {
	m := &tableMeta{cols: []colInfo{
		{name: "name", pgType: "text"},
		{name: "age", pgType: "integer"},
		{name: "price", pgType: "numeric"},
		{name: "pw", pgType: "bytea"},
		{name: "gone", pgType: "text"},
	}}
	r := baseFromJSON(m, `{"name":"Rex","age":3,"price":12.5,"pw":"\\x00ff","gone":null,"extra":"ignored"}`)
	if r["name"] != "Rex" || r["age"] != "3" || r["price"] != "12.5" || r["gone"] != nil {
		t.Fatalf("got %#v", r)
	}
	if !bytes.Equal(r["pw"].([]byte), []byte{0, 0xff}) {
		t.Fatalf("pw = %#v", r["pw"])
	}
	if _, ok := r["extra"]; ok {
		t.Fatal("columns outside the table must be ignored")
	}
}

func TestIsTestMember(t *testing.T) {
	yes := []row{
		{"email": "vet.test@vetapp.ge"},
		{"email": "Someone@Example.com"},
		{"email": "codex-qa@gmail.com"},
		{"email": "a@b.ge", "zip": "999000999"},
		{"email": "a@b.ge", "last_name": "99900011122"},
	}
	for _, r := range yes {
		if !isTestMember(r) {
			t.Errorf("%v should be a test member", r)
		}
	}
	if isTestMember(row{"email": "clinic@gmail.com", "zip": "400400071", "last_name": "01001012345"}) {
		t.Error("a real clinic was treated as test data")
	}
}

func TestRowHashIgnoresFormatting(t *testing.T) {
	m := &tableMeta{cols: []colInfo{{name: "d"}, {name: "p"}}}
	a := rowHash(m, row{"d": "2026-12-06T10:00:00Z", "p": "12.50"})
	b := rowHash(m, row{"d": "2026-12-06 10:00:00", "p": "12.5"})
	if a != b {
		t.Fatal("hash depends on formatting")
	}
	if a == rowHash(m, row{"d": "2026-12-06 10:00:01", "p": "12.5"}) {
		t.Fatal("hash missed a change")
	}
}

func TestTranslateForward(t *testing.T) {
	mirrors = map[string]map[int64]int64{"pets": {5001: 1000000004}}
	defer func() { mirrors = map[string]map[int64]int64{} }()
	batch := [][]interface{}{{"77", "5001", "x"}, {"78", "12", "y"}}
	translateForward("vaccination", []string{"id", "uuid", "name"}, batch)
	if batch[0][1] != "1000000004" || batch[1][1] != "12" {
		t.Fatalf("got %v", batch)
	}
}
