package bili

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
)

// CheckCommentReply 核对楼中楼里是否有本账号直接回复目标评论。只有读到目标
// 并遍历完整楼层后，才返回明确的未回复；失败或分页不完整一律返回 unknown。
func (c *Client) CheckCommentReply(ctx context.Context, selfID string, item MsgfeedItem) (status, outboundID string) {
	if item.BusinessID <= 0 || !isDigits(item.SubjectID) || !isDigits(item.SourceID) ||
		!isDigits(selfID) || selfID == "0" {
		return "unknown", ""
	}
	root := item.RootID
	if root == "" || root == "0" {
		root = item.SourceID
	}
	if !isDigits(root) {
		return "unknown", ""
	}
	const pageSize, maxPages = 20, 5
	params := url.Values{
		"oid": {item.SubjectID}, "type": {strconv.Itoa(item.BusinessID)},
		"root": {root}, "ps": {strconv.Itoa(pageSize)},
	}
	found := false
	ambiguous := false
	var total *int
	seen := make(map[string]struct{})
	for pn := 1; pn <= maxPages; pn++ {
		params.Set("pn", strconv.Itoa(pn))
		page, err := c.commentReplies(ctx, params)
		if err != nil || page.Page.Number != pn || page.Page.Size != pageSize || page.Page.Count == nil ||
			*page.Page.Count < 0 || (total != nil && *total != *page.Page.Count) ||
			msgfeedID(page.Root.ID) != root {
			return "unknown", ""
		}
		total = page.Page.Count
		if root == item.SourceID && msgfeedID(page.Root.author()) == item.UserMID {
			found = true
		}
		for _, reply := range page.Replies {
			rpid, mid := msgfeedID(reply.ID), msgfeedID(reply.author())
			if rpid == "" || mid == "" || msgfeedID(reply.Root) != root {
				return "unknown", ""
			}
			if _, duplicate := seen[rpid]; duplicate {
				return "unknown", ""
			}
			seen[rpid] = struct{}{}
			if rpid == item.SourceID && mid == item.UserMID {
				found = true
			}
			if mid == selfID && msgfeedID(reply.Parent) == item.SourceID {
				return "true", rpid
			}
			if mid == selfID && msgfeedID(reply.Parent) == "" {
				ambiguous = true
			}
		}
		remaining := *total - (pn-1)*pageSize
		if remaining < 0 || len(page.Replies) != min(remaining, pageSize) {
			return "unknown", ""
		}
		if len(seen) == *total && found && !ambiguous {
			return "false", ""
		}
		if len(seen) == *total {
			break
		}
	}
	return "unknown", ""
}

type commentReply struct {
	ID     json.RawMessage `json:"rpid"`
	MID    json.RawMessage `json:"mid"`
	Root   json.RawMessage `json:"root"`
	Parent json.RawMessage `json:"parent"`
	Member struct {
		MID json.RawMessage `json:"mid"`
	} `json:"member"`
}

func (r commentReply) author() json.RawMessage {
	if msgfeedID(r.MID) != "" {
		return r.MID
	}
	return r.Member.MID
}

type commentRepliesPage struct {
	Root    commentReply   `json:"root"`
	Replies []commentReply `json:"replies"`
	Page    struct {
		Number int  `json:"num"`
		Size   int  `json:"size"`
		Count  *int `json:"count"`
	} `json:"page"`
}

func (c *Client) commentReplies(ctx context.Context, params url.Values) (commentRepliesPage, error) {
	var data commentRepliesPage
	if c == nil {
		return data, errors.New("评论客户端未初始化")
	}
	err := c.do(ctx, "comment_replies", http.MethodGet,
		c.api+"/x/v2/reply/reply?"+params.Encode(), nil, &data)
	return data, err
}
