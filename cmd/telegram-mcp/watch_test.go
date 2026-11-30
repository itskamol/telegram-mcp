package main

import (
	"strings"
	"testing"
	"time"
)

func TestWatchFlags(t *testing.T) {
	o, err := parseWatchFlags(nil)
	if err != nil {
		t.Fatal(err)
	}
	if o.settle != 0 || o.maxWait != 120*time.Second || o.consumer != "default" {
		t.Fatalf("defaults %+v, want settle 0, max wait 120s", o)
	}
	o, err = parseWatchFlags([]string{"--consumer", "pos", "--settle", "30s", "--max-wait", "2m"})
	if err != nil {
		t.Fatal(err)
	}
	if o.settle != 30*time.Second || o.maxWait != 2*time.Minute || o.consumer != "pos" {
		t.Fatalf("parsed %+v", o)
	}

	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"--settle", "30"}, "a duration such as 30s"},
		{[]string{"--max-wait", "soon"}, "a duration such as 30s"},
		{[]string{"--settle", "-5s"}, "negative"},
		{[]string{"--settle", "30s", "--max-wait", "0s"}, "--max-wait"},
		{[]string{"--settle", "3m"}, "longer than --max-wait"},
	} {
		if _, err := parseWatchFlags(c.args); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%v: error %v, want one about %q", c.args, err, c.want)
		}
	}
}
