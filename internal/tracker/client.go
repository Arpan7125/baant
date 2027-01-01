package tracker

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"unicode"

	"github.com/Arpan7125/baant/internal/pieces"
)

// Client talks to a tracker.
type Client struct {
	URL  string
	HTTP *http.Client
}

func (c *Client) do(ctx context.Context, method, path string, body []byte, sig string, into any) error {
	request, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(c.URL, "/")+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	if sig != "" {
		request.Header.Set(signature, sig)
	}
	response, err := c.HTTP.Do(request)
	if err != nil {
		return fmt.Errorf("the tracker cannot be reached: %w", err)
	}
	defer response.Body.Close()
	data, err := io.ReadAll(io.LimitReader(response.Body, 4<<20))
	if err != nil {
		return err
	}
	if response.StatusCode != http.StatusOK {
		var problem struct{ Error string }
		if json.Unmarshal(data, &problem) == nil && problem.Error != "" {
			return errors.New("the tracker says: " + strings.Map(printable, problem.Error))
		}
		return errors.New("the tracker answered " + response.Status)
	}
	if into == nil {
		return nil
	}
	return json.Unmarshal(data, into)
}

func printable(r rune) rune {
	if unicode.IsPrint(r) {
		return r
	}
	return -1
}

func (c *Client) Announce(ctx context.Context, key ed25519.PrivateKey, a Announcement) error {
	body, sig, err := Sign(key, a)
	if err != nil {
		return err
	}
	return c.do(ctx, http.MethodPost, "/announce", body, sig, nil)
}

func (c *Client) Search(ctx context.Context, query string) (found Found, err error) {
	err = c.do(ctx, http.MethodGet, "/files?q="+url.QueryEscape(query), nil, "", &found)
	return found, err
}

// File looks up one file. The answer is nil if nobody has it right now.
func (c *Client) File(ctx context.Context, id pieces.Hash) (*Result, error) {
	var found Found
	if err := c.do(ctx, http.MethodGet, "/files/"+id.String(), nil, "", &found); err != nil || len(found.Results) == 0 {
		return nil, err
	}
	return &found.Results[0], nil
}

func (c *Client) Peers(ctx context.Context, id pieces.Hash) (peers []Peer, err error) {
	err = c.do(ctx, http.MethodGet, "/files/"+id.String()+"/peers", nil, "", &peers)
	// A bad tracker must not make us ask for anything but files: only plain addresses are accepted.
	return slices.DeleteFunc(peers, func(p Peer) bool {
		_, bad := netip.ParseAddrPort(p.Address)
		return bad != nil
	}), err
}
