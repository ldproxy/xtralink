package jobs

import (
	"fmt"

	"github.com/ldproxy/xtralink/app"
	"github.com/ldproxy/xtralink/model"
)

// GetState returns what the last successful Job of an exclusive kind
// carried for the next one, or nil if none has yet.
func GetState(appCtx *app.AppContext, kind string) (*model.RunState, error) {
	state, err := appCtx.Jobs.GetRunState(kind)
	if err != nil {
		return nil, fmt.Errorf("could not get run state of %s: %w", kind, err)
	}
	return state, nil
}

// ResetState forgets the run state of kind, so its next Job starts from
// scratch.
func ResetState(appCtx *app.AppContext, kind string) error {
	if err := appCtx.Jobs.ResetRunState(kind); err != nil {
		return fmt.Errorf("could not reset run state of %s: %w", kind, err)
	}
	return nil
}
