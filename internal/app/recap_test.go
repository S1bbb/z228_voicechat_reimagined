package app

import (
	"encoding/json"
	"testing"
	"zalupa228local/internal/store"
)

func TestRecapUsesOnlyAuthenticatedSession(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	h := &Hub{opts: Options{Store: st}, sessions: map[string]*session{}}
	for _, verified := range []bool{false, true} {
		s := &session{id: "session", nickname: "Alice", accountVerified: verified, out: make(chan []byte, 1)}
		h.sessions[s.id] = s
		h.handle(s, &inMsg{Type: "year-recap", Nickname: "Bob"})
		var msg struct {
			Recap *store.Recap `json:"recap"`
		}
		if err := json.Unmarshal(<-s.out, &msg); err != nil || msg.Recap == nil {
			t.Fatalf("response: %v", err)
		}
		me := msg.Recap.Me
		if verified && (me == nil || me.Name != "Alice") || !verified && me != nil {
			t.Fatalf("unexpected user: %+v", me)
		}
	}
}
