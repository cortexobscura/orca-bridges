package kallisti

import (
	"context"
	"net/http"
)

// Channel is a text channel. Name is free text.
type Channel struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

// ChannelList returns the text channels the account sees, with their names.
func (c *Client) ChannelList(ctx context.Context) ([]Channel, error) {
	var r struct {
		Channels []Channel `json:"channels"`
	}
	err := c.call(ctx, http.MethodGet, "channels", nil, http.StatusOK, &r)
	return r.Channels, err
}
