package qq

import (
	"encoding/json"
	"testing"
)

func TestNoticeIngress(t *testing.T) {
	var p oneBotEvent
	if err := json.Unmarshal([]byte(`{"post_type":"notice","notice_type":"notify","sub_type":"poke","target_id":1,"self_id":1,"user_id":2,"time":10}`), &p); err != nil {
		t.Fatal(err)
	}
	e, ok, err := (&Channel{selfID: "1"}).mapEvent(p)
	if !ok || err != nil || e.ThreadID != "qq:1:private:2" {
		t.Fatal("private poke dropped", err)
	}
}
