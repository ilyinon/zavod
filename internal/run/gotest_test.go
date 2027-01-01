package run

import (
	"reviewloop/internal/contract"
	"strings"
	"testing"
)

func TestStructuredTests(t *testing.T) {
	const pass = `{"Action":"start","Package":"pkg"}
{"Action":"run","Package":"pkg","Test":"TestX/sub"}
{"Action":"pass","Package":"pkg","Test":"TestX/sub"}
{"Action":"pass","Package":"pkg"}`
	const empty = `{"Action":"start","Package":"other"}{"Action":"skip","Package":"other"}`
	for _, tc := range []struct {
		stream, name string
		ok           bool
	}{
		{pass + empty, "TestX/sub", true}, {pass, "TestX", false}, {empty, "", false}, {pass + "{", "", false}, {pass[:strings.LastIndex(pass, "{")], "", false}, {strings.Replace(pass, "pass", "skip", 1), "", false}, {strings.Replace(pass, "pass", "fail", 1), "", false}, {pass + `{"Action":"output","Package":"pkg","Output":"ok pkg (cached)"}`, "", false},
	} {
		var ids []contract.TestName
		if tc.name != "" {
			ids = []contract.TestName{{Package: "pkg", Test: tc.name}}
		}
		s := summarizeTests(tc.stream, ids)
		if (s.Error == "") != tc.ok {
			t.Fatalf("%+v: %+v", tc, s)
		}
	}
}
