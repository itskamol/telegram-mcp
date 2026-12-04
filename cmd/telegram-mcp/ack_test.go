package main

import (
	"strings"
	"testing"
)

func TestAckFlags(t *testing.T) {
	o, err := parseAckFlags([]string{"--consumer", "pos", "--cursor", "17", "--account", "work"})
	if err != nil {
		t.Fatal(err)
	}
	if o.consumer != "pos" || o.cursor != 17 || o.account != "work" {
		t.Fatalf("parsed %+v", o)
	}
	if o, err = parseAckFlags([]string{"--consumer", "pos", "--cursor", "1"}); err != nil || o.account == "" {
		t.Fatalf("default account: %+v, %v", o, err)
	}
	for _, c := range []struct {
		args []string
		want string
	}{
		{nil, "usage: telegram-mcp ack"},
		{[]string{"--consumer", "pos"}, "usage: telegram-mcp ack"},
		{[]string{"--cursor", "3"}, "usage: telegram-mcp ack"},
		{[]string{"--consumer", "pos", "--cursor", "0"}, "usage: telegram-mcp ack"},
		{[]string{"--consumer", "pos", "--cursor", "-2"}, "usage: telegram-mcp ack"},
		{[]string{"--consumer", "pos", "--cursor", "soon"}, "invalid value"},
		{[]string{"--consumer", "a b", "--cursor", "3"}, "consumer must be"},
		{[]string{"--consumer", "pos", "--cursor", "3", "--account", "../x"}, "account"},
	} {
		if _, err := parseAckFlags(c.args); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%v: error %v, want one about %q", c.args, err, c.want)
		}
	}
}
