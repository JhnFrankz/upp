package engine

import (
	"context"
	"fmt"

	"github.com/JhnFrankz/upp/internal/adapters"
)

// disabledManagerAdapter wraps an official delegated tool whose owning manager
// is disabled (absent from the active session adapter list). It fails closed
// instead of letting DelegatedCheck resurrect the disabled manager from the
// global registry.
type disabledManagerAdapter struct {
	adapters.Adapter
	managerID string
}

func (d *disabledManagerAdapter) Check(_ context.Context) (adapters.UpdateInfo, error) {
	return adapters.UpdateInfo{}, disabledManagerError(d.managerID, d.Name())
}

func (d *disabledManagerAdapter) Unwrap() adapters.Adapter {
	return d.Adapter
}

func isCustomAdapter(a adapters.Adapter) bool {
	if a == nil {
		return false
	}
	inner := adapters.UnwrapAdapter(a)
	if _, ok := inner.(*adapters.CustomAdapter); ok {
		return true
	}
	if c, ok := inner.(interface{ IsCustom() bool }); ok {
		return c.IsCustom()
	}
	return false
}

func disabledManagerError(managerID, toolID string) error {
	return fmt.Errorf("manager %q is disabled in configuration; disable %q or enable %q", managerID, toolID, managerID)
}

// ownedCheckerAdapter delegates Check to a PackageChecker for an owned tool.
type ownedCheckerAdapter struct {
	adapters.Adapter
	checker adapters.PackageChecker
	pkg     string
}

func (o *ownedCheckerAdapter) Check(ctx context.Context) (adapters.UpdateInfo, error) {
	if det, ok := o.checker.(interface{ Detect() bool }); ok && !det.Detect() {
		if vp, ok := o.Adapter.(interface {
			CurrentVersion(context.Context) (string, error)
		}); ok {
			cur, cerr := vp.CurrentVersion(ctx)
			if cerr != nil {
				return adapters.UpdateInfo{}, cerr
			}
			return adapters.UpdateInfo{
				CurrentVersion:   cur,
				LatestVersion:    cur,
				UpdateAvailable:  false,
				OwnerUnavailable: true,
			}, nil
		}
		if ca, ok := adapters.UnwrapAdapter(o.Adapter).(*adapters.CustomAdapter); ok && ca.HasManagerChecker() {
			return adapters.UpdateInfo{OwnerUnavailable: true}, nil
		}
		return o.Adapter.Check(ctx)
	}
	info, err := o.checker.CheckPackage(ctx, o.pkg)
	if err != nil {
		return adapters.UpdateInfo{}, err
	}
	if info != (adapters.UpdateInfo{}) {
		return info, nil
	}
	// Do not fall back to a manager-delegating CustomAdapter.Check(), which
	// would invoke the exact same CheckPackage call a second time (F-40).
	if ca, ok := adapters.UnwrapAdapter(o.Adapter).(*adapters.CustomAdapter); ok && ca.HasManagerChecker() {
		return adapters.UpdateInfo{}, nil
	}
	if vp, ok := o.Adapter.(interface {
		CurrentVersion(context.Context) (string, error)
	}); ok {
		cur, cerr := vp.CurrentVersion(ctx)
		if cerr != nil {
			return adapters.UpdateInfo{}, cerr
		}
		return adapters.UpdateInfo{
			CurrentVersion:  cur,
			LatestVersion:   cur,
			UpdateAvailable: false,
		}, nil
	}
	return o.Adapter.Check(ctx)
}

func (o *ownedCheckerAdapter) Unwrap() adapters.Adapter {
	return o.Adapter
}

// PrepareCheckAdapters wraps owned tools whose managers provide a PackageChecker.
func PrepareCheckAdapters(adapterList []adapters.Adapter, osName string, allAdapters ...[]adapters.Adapter) []adapters.Adapter {
	var list []adapters.Adapter
	if len(allAdapters) > 0 {
		list = allAdapters[0]
	}
	canonOS := normalizeOSName(osName)
	var idx adapterIndex
	if len(list) > 0 {
		idx = buildAdapterIndex(list)
	}

	result := make([]adapters.Adapter, len(adapterList))
	for i, a := range adapterList {
		if a == nil {
			result[i] = a
			continue
		}
		if _, ok := a.(*ownedCheckerAdapter); ok {
			result[i] = a
			continue
		}
		if _, ok := a.(*disabledManagerAdapter); ok {
			result[i] = a
			continue
		}
		info := a.Info()
		isCustom := isCustomAdapter(a)
		if !isCustom && len(info.Manager) == 0 {
			result[i] = a
			continue
		}
		var owner adapters.Adapter
		if list != nil {
			if idx != nil {
				owner = resolvingOwnerIndex(a, info, osName, canonOS, idx)
			}
		} else {
			owner = resolvingOwnerSlice(a, osName, nil)
		}
		declaredMgr := lookupOSMap(info.Manager, osName, canonOS)
		if owner != nil && declaredMgr != "" {
			if checker, ok := owner.(adapters.PackageChecker); ok {
				if pkg := lookupOSMap(info.ManagerPackage, osName, canonOS); pkg != "" {
					result[i] = &ownedCheckerAdapter{
						Adapter: a,
						checker: checker,
						pkg:     pkg,
					}
					continue
				}
			}
		} else if list != nil && !isCustom && declaredMgr != "" && owner == nil {
			result[i] = &disabledManagerAdapter{
				Adapter:   a,
				managerID: declaredMgr,
			}
			continue
		}
		result[i] = a
	}
	return result
}
