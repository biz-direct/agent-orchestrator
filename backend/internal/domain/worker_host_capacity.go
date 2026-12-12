package domain

import "math"

const (
	WorkerHostLimitFixed = "fixed"
	WorkerHostLimitAuto  = "auto"
	WorkerHostGB         = 1_000_000_000

	DefaultWorkerHostMemoryTarget = 80
	DefaultWorkerHostMinFreeGB    = 4
	DefaultWorkerHostFootprintGB  = 1.5
)

type WorkerHostAutoLimit struct {
	MemoryTarget float64 `json:"memoryTarget" minimum:"1" maximum:"100"`
	MinFreeGB    float64 `json:"minFreeGB" minimum:"0"`
	LoadPerCore  float64 `json:"loadPerCore" minimum:"0"`
	MaxWorkers   int     `json:"maxWorkers" minimum:"0" maximum:"64"`
	FootprintGB  float64 `json:"footprintGB" minimum:"0"`
}

func DefaultWorkerHostAutoLimit() WorkerHostAutoLimit {
	return WorkerHostAutoLimit{MemoryTarget: DefaultWorkerHostMemoryTarget, MinFreeGB: DefaultWorkerHostMinFreeGB}
}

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

type WorkerHostResources struct {
	TotalBytes     uint64  `json:"totalBytes"`
	AvailableBytes uint64  `json:"availableBytes"`
	Load5          float64 `json:"load5" description:"Five-minute load average, or -1 when unavailable."`
	CPUCount       int     `json:"cpuCount"`
}

func (r WorkerHostResources) Valid() bool {
	return r.TotalBytes > 0 && r.AvailableBytes <= r.TotalBytes &&
		r.CPUCount > 0 && (r.Load5 == -1 || finiteNonnegative(r.Load5))
}

func (l WorkerHostAutoLimit) ResourceLimit(r WorkerHostResources, reserveGB float64) string {
	available := float64(r.AvailableBytes) / WorkerHostGB
	if available-reserveGB < l.TargetFreeGB(r) {
		return "memory"
	}
	if available-reserveGB < l.MinFreeGB {
		return "floor"
	}
	if l.LoadPerCore > 0 && (r.Load5 < 0 || r.Load5/float64(r.CPUCount) >= l.LoadPerCore) {
		return "load"
	}
	return ""
}

func (l WorkerHostAutoLimit) TargetFreeGB(r WorkerHostResources) float64 {
	return float64(r.TotalBytes) / WorkerHostGB * ((100 - l.MemoryTarget) / 100)
}

func (l WorkerHostAutoLimit) PressureReason(r WorkerHostResources) string {
	if r.Load5 < 0 {
		l.LoadPerCore = 0
	}
	return l.ResourceLimit(r, 0)
}
