package ops

import (
	"context"

	"github.com/squeaky-joe/star-junkie/internal/features/wiki"
)

// wikiShips autocompletes ship names from the wiki feature's in-memory ship list.
func wikiShips(ctx context.Context, q string) []string { return wiki.SuggestShips(ctx, q, 24) }
