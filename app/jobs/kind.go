package jobs

import (
	"fmt"
	"slices"
	"strings"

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

// KindView is one row of `job kind list`.
type KindView struct {
	Kind         string
	Partials     string
	Exclusive    string
	OnConflict   string
	CarryOutputs string
	ExclusiveKey string
}

// ListKinds returns every kind a processor registered, sorted by kind.
// Unset fields show as "-".
func ListKinds(appCtx *app.AppContext) ([]KindView, error) {
	kinds, err := appCtx.Jobs.GetKinds()
	if err != nil {
		return nil, fmt.Errorf("could not list registered kinds: %w", err)
	}

	views := make([]KindView, 0, len(kinds))
	for kind, defaults := range kinds {
		view := KindView{Kind: kind, Partials: joinedOrDash(defaults.Partials), Exclusive: "-", OnConflict: "-", CarryOutputs: "-", ExclusiveKey: "-"}
		if defaults.Exclusive != nil {
			view.Exclusive = fmt.Sprint(*defaults.Exclusive)
		}
		if defaults.OnConflict != nil {
			view.OnConflict = string(*defaults.OnConflict)
		}
		if defaults.CarryOutputs != nil {
			view.CarryOutputs = joinedOrDash(*defaults.CarryOutputs)
		}
		if defaults.ExclusiveKey != nil && *defaults.ExclusiveKey != "" {
			view.ExclusiveKey = *defaults.ExclusiveKey
		}
		views = append(views, view)
	}
	slices.SortFunc(views, func(a, b KindView) int { return strings.Compare(a.Kind, b.Kind) })
	return views, nil
}

func joinedOrDash(values []string) string {
	if len(values) == 0 {
		return "-"
	}
	return strings.Join(values, ",")
}
