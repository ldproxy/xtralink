package jobs

import (
	"fmt"

	"github.com/ldproxy/xtralink/app"
	"github.com/ldproxy/xtralink/lib/jobs"
)

// GetKind returns what the processors of kind registered in the queue, or
// nil if none has started yet.
func GetKind(appCtx *app.AppContext, kind string) (*jobs.KindDefaults, error) {
	defaults, err := appCtx.Jobs.GetKind(kind)
	if err != nil {
		return nil, fmt.Errorf("could not get registered defaults of %s: %w", kind, err)
	}
	return defaults, nil
}
