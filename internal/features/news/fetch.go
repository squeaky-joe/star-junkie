package news

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"time"
)

const (
	maxBody    = 2 << 20 // 2 MiB is plenty for a feed
	maxRetries = 3
)

// Fetcher downloads feeds defensively: timeout, size limit, retries with backoff.
type Fetcher struct {
	Client  *http.Client
	Backoff time.Duration // first retry delay; doubles each time
}

func NewFetcher() *Fetcher {
	return &Fetcher{Client: &http.Client{Timeout: 20 * time.Second}, Backoff: 2 * time.Second}
}

// Fetch returns the parsed items of the feed at url.
func (f *Fetcher) Fetch(ctx context.Context, url string) ([]Item, error) {
	var lastErr error
	delay := f.Backoff
	for attempt := 0; attempt < maxRetries; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(delay):
			}
			delay *= 2
		}
		body, retry, err := f.get(ctx, url)
		if err == nil {
			return ParseFeed(body)
		}
		lastErr = err
		if !retry {
			break
		}
	}
	return nil, lastErr
}

// get returns the body; retry says whether trying again could help.
func (f *Fetcher) get(ctx context.Context, url string) ([]byte, bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, false, err
	}
	req.Header.Set("User-Agent", "star-junkie-discord-bot (news feed)")
	req.Header.Set("Accept", "application/rss+xml, application/atom+xml, application/xml, text/xml")
	resp, err := f.Client.Do(req)
	if err != nil {
		return nil, ctx.Err() == nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, resp.StatusCode >= 500 || resp.StatusCode == http.StatusTooManyRequests, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		return nil, true, err
	}
	if len(body) > maxBody {
		return nil, false, fmt.Errorf("feed larger than %d bytes", maxBody)
	}
	return body, false, nil
}
