package bilibili

import (
	"context"
	"testing"
	"time"

	"RaiseMyFish/internal/bili"
)

func TestVerifyDMSessionReplyChecksOriginalAndLaterOutbound(t *testing.T) {
	at := time.Unix(1_700_000_000, 0)
	inbound := bili.DMMessage{MsgKey: "31", Seqno: "8", SenderUID: "2", Timestamp: at.Unix()}
	nextPeer := bili.DMMessage{MsgKey: "32", Seqno: "9", SenderUID: "2"}
	nextSelf := bili.DMMessage{MsgKey: "33", Seqno: "10", SenderUID: "1"}
	for _, tc := range []struct {
		name   string
		first  bili.DMMessagePage
		second bili.DMMessagePage
		status string
		id     string
	}{
		{"exact inbound", bili.DMMessagePage{Messages: []bili.DMMessage{nextPeer, inbound}, Count: 2}, bili.DMMessagePage{}, "false", ""},
		{"later outbound on newer page", bili.DMMessagePage{Messages: []bili.DMMessage{nextSelf, nextPeer}, Count: 2, HasMore: true},
			bili.DMMessagePage{Messages: []bili.DMMessage{inbound}, Count: 1}, "true", "33"},
		{"filtered message", bili.DMMessagePage{Messages: []bili.DMMessage{inbound}, Count: 2}, bili.DMMessagePage{}, "unknown", ""},
		{"filtered earlier system message", bili.DMMessagePage{Messages: []bili.DMMessage{inbound},
			Skipped: []bili.DMMessage{{Seqno: "7"}}, Count: 2}, bili.DMMessagePage{}, "false", ""},
		{"filtered later outbound", bili.DMMessagePage{Messages: []bili.DMMessage{inbound},
			Skipped: []bili.DMMessage{nextSelf}, Count: 2}, bili.DMMessagePage{}, "true", "33"},
		{"filtered later unknown sender", bili.DMMessagePage{Messages: []bili.DMMessage{inbound},
			Skipped: []bili.DMMessage{{Seqno: "9"}}, Count: 2}, bili.DMMessagePage{}, "unknown", ""},
		{"target absent", bili.DMMessagePage{Messages: []bili.DMMessage{nextSelf}, Count: 1}, bili.DMMessagePage{}, "unknown", ""},
		{"repeated page", bili.DMMessagePage{Messages: []bili.DMMessage{nextPeer}, Count: 1, HasMore: true},
			bili.DMMessagePage{Messages: []bili.DMMessage{nextPeer}, Count: 1}, "unknown", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fetch := func(_ context.Context, peer string, _ int, end string) (bili.DMMessagePage, error) {
				if peer != "2" {
					t.Fatal("账号绑定错误")
				}
				switch end {
				case "":
					return tc.first, nil
				case "9":
					return tc.second, nil
				default:
					t.Fatalf("历史页游标错误：%s", end)
					return bili.DMMessagePage{}, nil
				}
			}
			if status, id := verifyDMSessionReply(context.Background(), fetch, "1", "2", "31", 8, at); status != tc.status || id != tc.id {
				t.Fatalf("平台核对结果 = %s/%s，期望 %s/%s", status, id, tc.status, tc.id)
			}
		})
	}
}
