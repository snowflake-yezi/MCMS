package stalwart

import (
	"context"
	"errors"
	"fmt"
)

func (client *Client) InboxPage(ctx context.Context, offset, limit int, search string) ([]Message, int, error) {
	if offset < 0 || limit < 1 || limit > 100 {
		return nil, 0, errors.New("invalid inbox page")
	}
	folders, err := client.Folders(ctx)
	if err != nil {
		return nil, 0, fmt.Errorf("locate inbox: %w", err)
	}
	var folderID string
	for _, folder := range folders {
		if folder.Role == "inbox" {
			folderID = folder.ID
			break
		}
	}
	if folderID == "" {
		return nil, 0, errors.New("missing inbox")
	}
	filter := map[string]string{"inMailbox": folderID}
	if search != "" {
		filter["text"] = search
	}
	args := map[string]any{
		"position": offset, "limit": limit, "calculateTotal": true, "filter": filter,
		"sort": []any{map[string]any{"property": "receivedAt", "isAscending": false}},
	}
	var page ListResult
	if err := client.call(ctx, "Email/query", args, &page); err != nil {
		return nil, 0, fmt.Errorf("query inbox: %w", err)
	}
	if page.Total == nil || *page.Total < 0 || len(page.IDs) > limit || len(page.IDs) > *page.Total {
		return nil, 0, errors.New("invalid inbox page response")
	}
	if len(page.IDs) == 0 {
		return []Message{}, *page.Total, nil
	}
	found, missing, err := client.fetch(ctx, page.IDs, 0, 0, nil)
	if err != nil {
		return nil, 0, fmt.Errorf("read inbox metadata: %w", err)
	}
	byID := make(map[string]Message, len(found))
	for _, msg := range found {
		byID[msg.ID] = msg
	}
	for _, id := range missing {
		byID[id] = Message{}
	}
	messages := make([]Message, 0, len(found))
	for _, id := range page.IDs {
		msg, ok := byID[id]
		if !ok || id == "" {
			return nil, 0, errors.New("inconsistent inbox metadata")
		}
		delete(byID, id)
		if msg.ID != "" {
			messages = append(messages, msg)
		}
	}
	return messages, *page.Total, nil
}
