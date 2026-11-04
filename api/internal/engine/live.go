package engine

import (
	"context"

	alldebrid "github.com/pierre-emmanuelJ/open-alldebrid/sdks/go"
)

// liveDebrid lists magnets with AllDebrid's live mode: after a first full
// listing, each poll only transfers the magnets that changed, instead of the
// whole account every time.
type liveDebrid struct {
	*alldebrid.Client
	live *alldebrid.LiveMagnets
}

// NewDebrid returns the AllDebrid client the engine should use.
func NewDebrid(c *alldebrid.Client) Debrid {
	return liveDebrid{Client: c, live: c.LiveMagnets()}
}

func (l liveDebrid) Magnets(ctx context.Context) ([]alldebrid.Magnet, error) {
	return l.live.Poll(ctx)
}
