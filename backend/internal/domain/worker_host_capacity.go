package domain

import "math"

// Worker host limit modes, decimal GB units, and auto-limit defaults.
const (
	WorkerHostLimitFixed = "fixed"
	WorkerHostLimitAuto  = "auto"
	WorkerHostGB         = 1_000_000_000

	DefaultWorkerHostMemoryTarget = 80
	DefaultWorkerHostMinFreeGB    = 4
	DefaultWorkerHostFootprintGB  = 1.5
)

// WorkerHostAutoLimit defines the admission policy for one server.
type WorkerHostAutoLimit struct {
	MemoryTarget float64 `json:"memoryTarget" minimum:"1" maximum:"100"`
	MinFreeGB    float64 `json:"minFreeGB" minimum:"0"`
	LoadPerCore  float64 `json:"loadPerCore" minimum:"0"`
	MaxWorkers   int     `json:"maxWorkers" minimum:"0" maximum:"64"`
	FootprintGB  float64 `json:"footprintGB" minimum:"0"`
}

// DefaultWorkerHostAutoLimit returns the initial auto policy with the optional gates disabled.
func DefaultWorkerHostAutoLimit() WorkerHostAutoLimit {
	return WorkerHostAutoLimit{MemoryTarget: DefaultWorkerHostMemoryTarget, MinFreeGB: DefaultWorkerHostMinFreeGB}
}

// InvalidField names the first invalid setting, or returns an empty string.
func (l WorkerHostAutoLimit) InvalidField() string {
	switch {
	case !finiteNonnegative(l.MemoryTarget) || l.MemoryTarget < 1 || l.MemoryTarget > 100:
		return "memoryTarget"
	case !finiteNonnegative(l.MinFreeGB):
		return "minFreeGB"
	case !finiteNonnegative(l.LoadPerCore):
		return "loadPerCore"
	case l.MaxWorkers < 0 || l.MaxWorkers > MaxWorkerHostWorkerLimit:
		return "maxWorkers"
	case !finiteNonnegative(l.FootprintGB):
		return "footprintGB"
	}
	return ""
}

func finiteNonnegative(n float64) bool {
	return n >= 0 && !math.IsInf(n, 0)
}

// WorkerHostResources is one server memory and load measurement.
type WorkerHostResources struct {
	TotalBytes     uint64  `json:"totalBytes"`
	AvailableBytes uint64  `json:"availableBytes"`
	Load5          float64 `json:"load5" description:"Five-minute load average, or -1 when unavailable."`
	CPUCount       int     `json:"cpuCount"`
}

// Valid reports whether the reading has usable memory and CPU figures or an unavailable load sentinel.
func (r WorkerHostResources) Valid() bool {
	return r.TotalBytes > 0 && r.AvailableBytes <= r.TotalBytes &&
		r.CPUCount > 0 && (r.Load5 == -1 || finiteNonnegative(r.Load5))
}

// ResourceLimit names the first resource gate that refuses the projected reservation.
func (l WorkerHostAutoLimit) ResourceLimit(r WorkerHostResources, reserveGB float64) string {
	if reason := l.memoryLimit(r, reserveGB); reason != "" {
		return reason
	}
	if l.LoadPerCore > 0 && (r.Load5 < 0 || r.Load5/float64(r.CPUCount) >= l.LoadPerCore) {
		return "load"
	}
	return ""
}

func (l WorkerHostAutoLimit) memoryLimit(r WorkerHostResources, reserveGB float64) string {
	available := float64(r.AvailableBytes)/WorkerHostGB - reserveGB
	if available < l.TargetFreeGB(r) {
		return "memory"
	}
	if available < l.MinFreeGB {
		return "floor"
	}
	return ""
}

// TargetFreeGB is the available memory required by the used-memory target.
func (l WorkerHostAutoLimit) TargetFreeGB(r WorkerHostResources) float64 {
	return float64(r.TotalBytes) / WorkerHostGB * ((100 - l.MemoryTarget) / 100)
}

// PressureReason names an exceeded target based on observed usage.
func (l WorkerHostAutoLimit) PressureReason(r WorkerHostResources) string {
	if r.Load5 < 0 {
		l.LoadPerCore = 0
	}
	return l.ResourceLimit(r, 0)
}

// MemoryPressureReason names the observed memory threshold that can trigger parking.
func (l WorkerHostAutoLimit) MemoryPressureReason(r WorkerHostResources) string {
	return l.memoryLimit(r, 0)
}
