package form

import "testing"

func TestLostReplySkippedRevisionIsNotProof(t *testing.T) {
	shown, sent := Shown{}, map[string]OwnWrite{}
	shown.AwaitReply("name", "A", "B", 4, map[string]string{}, sent)
	if adopt, expire := sent["name"].Check("B", 6); adopt || !expire {
		t.Fatalf("later B must not move the conflict guard: adopt=%v expire=%v", adopt, expire)
	}
}

func TestDelayedOwnWriteWhileTyping(t *testing.T) {
	for current, want := range map[string]string{"sent": "sent", "foreign": "before"} {
		shown := Shown{"name": "before"}
		start := map[string]string{"name": "before"}
		sent := map[string]OwnWrite{}
		shown.AwaitReply("name", "before", "sent", 4, start, sent)
		if _, pinned := start["name"]; pinned {
			t.Fatal("first keystroke still masks adoption")
		}
		w, ok := sent["name"]
		if !ok {
			t.Fatal("lost the pending write")
		}
		if adopt, expire := w.Check("before", 4); adopt || expire {
			t.Fatal("same snapshot consumed the pending write")
		}
		adopt, expire := w.Check(current, 5)
		if !expire {
			t.Fatal("expectation survived the next snapshot")
		}
		if adopt {
			shown.Adopt("name", current, w.Value)
		}
		if got := shown.Start("name", current); got != want {
			t.Errorf("snapshot %q: subsequent typing starts at %q, want %q", current, got, want)
		}
	}
}

func TestLostReplyKeepsNewTypingBasedOnConfirmedValue(t *testing.T) {
	shown := Shown{"intent": "before"}
	if start, confirmed := shown.Recover("intent", "before", "", ""); !confirmed || start != "" || shown["intent"] != "" {
		t.Fatal("cleared intent was not adopted")
	}
	for _, current := range []string{"before", "sent", "elsewhere", ""} {
		shown := Shown{"name": "before"}
		start, confirmed := shown.Recover("name", "before", "sent", current)
		want := "before"
		if current == "sent" {
			want = "sent"
		}
		if start != want || shown["name"] != want || confirmed != (current == "sent") {
			t.Errorf("snapshot %q: start %q, shown %q, confirmed %v", current, start, shown["name"], confirmed)
		}
	}
}

func TestChangeWithoutInput(t *testing.T) {
	var events TextEvents
	if !events.Change("") {
		t.Fatal("missed change-only clear")
	}
	events.Input("typed")
	if events.Change("typed") {
		t.Fatal("blur recreated an already recorded edit")
	}
	events.Input("partial")
	if !events.Change("completed") {
		t.Fatal("missed final value delivered only by change")
	}
}
