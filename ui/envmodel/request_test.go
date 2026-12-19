package envmodel

import (
	"strings"
	"testing"
)

// A write is built from values captured when the button was pressed: the
// request names its environment, so a later switch of the panel cannot send it
// to the other one.
func TestRequestsCarryTheirOwnEnvironment(t *testing.T) {
	for _, env := range []string{"draft", "prod"} {
		set := SetRequest("p1", env, "MAIL_KEY", "tab-1", "v-"+"1", true)
		if set.Method != "PUT" || !strings.Contains(set.URL, "/environments/"+env+"/values/MAIL_KEY") || !strings.Contains(set.Body, `"secret":true`) {
			t.Errorf("%s set = %+v", env, set)
		}
		del := DeleteRequest("p1", env, "MAIL_KEY", "tab-1")
		if del.Method != "DELETE" || !strings.Contains(del.URL, "/environments/"+env+"/values/MAIL_KEY") || !strings.Contains(del.Body, `"session":"tab-1"`) {
			t.Errorf("%s delete = %+v", env, del)
		}
	}
	a, b := SetRequest("p1", "draft", "X", "s", "v", false), SetRequest("p1", "prod", "X", "s", "v", false)
	if a.URL == b.URL {
		t.Fatal("two environments built the same URL")
	}
}
