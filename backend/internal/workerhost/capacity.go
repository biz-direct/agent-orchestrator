package workerhost

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"net/http"
	"slices"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
)

const (
	// CapacityCapability is advertised by hosts that support auto worker limits.
	CapacityCapability = 1
	// LimitRecoveryCapability is advertised by hosts whose workers follow the
	// placing computer's usage-limit account handoff setting.
	LimitRecoveryCapability = 1
	capacityPath            = "/api/v1/remote-host/capacity"
	footprintWindow         = 24 * time.Hour
)

// AutoLimitChange replaces the auto policy fields supplied by the caller.
type AutoLimitChange struct {
	MemoryTarget *float64 `json:"memoryTarget,omitempty" minimum:"1" maximum:"100"`
	MinFreeGB    *float64 `json:"minFreeGB,omitempty" minimum:"0"`
	LoadPerCore  *float64 `json:"loadPerCore,omitempty" minimum:"0" description:"Zero disables the CPU gate."`
	MaxWorkers   *int     `json:"maxWorkers,omitempty" minimum:"0" maximum:"64" description:"Zero disables the hard cap."`
	FootprintGB  *float64 `json:"footprintGB,omitempty" minimum:"0" description:"Zero uses the learned estimate or its default."`
}

func (s *Service) updatedAutoLimit(ctx context.Context, host domain.WorkerHost, change SettingsChange) (domain.WorkerHostAutoLimit, error) {
	limit := host.Settings.AutoLimit
	switch change.LimitMode {
	case domain.WorkerHostLimitFixed:
		limit = domain.WorkerHostAutoLimit{}
	case domain.WorkerHostLimitAuto:
		if change.WorkerLimit != nil {
			return limit, invalidCapacitySetting("workerLimit", "Choose an auto limit or a fixed worker count")
		}
		if limit.MemoryTarget == 0 {
			limit = domain.DefaultWorkerHostAutoLimit()
		}
	case "":
		if change.WorkerLimit != nil {
			limit = domain.WorkerHostAutoLimit{}
		}
	default:
		return limit, invalidCapacitySetting("limitMode", "limitMode must be fixed or auto")
	}
	if change.AutoLimit != nil {
		if limit.MemoryTarget == 0 {
			return limit, invalidCapacitySetting("autoLimit", "Auto limit settings require auto limit mode")
		}
		values := change.AutoLimit
		for _, field := range []struct{ value, target *float64 }{
			{values.MemoryTarget, &limit.MemoryTarget}, {values.MinFreeGB, &limit.MinFreeGB},
			{values.LoadPerCore, &limit.LoadPerCore}, {values.FootprintGB, &limit.FootprintGB},
		} {
			if field.value != nil {
				*field.target = *field.value
			}
		}
		if values.MaxWorkers != nil {
			limit.MaxWorkers = *values.MaxWorkers
		}
	}
	if change.LimitMode == domain.WorkerHostLimitAuto || change.AutoLimit != nil {
		if field := limit.InvalidField(); field != "" {
			return limit, invalidCapacitySetting(field, field+" is outside the supported range")
		}
		c, _, err := s.clientFor(ctx, host.Name)
		if err != nil {
			return limit, err
		}
		identity, err := readHostIdentity(ctx, c)
		if err != nil {
			return limit, apierr.Unavailable("WORKER_HOST_UNREACHABLE", "Could not reach server "+host.Name+": "+err.Error())
		}
		if !ProtocolSupported(identity.WorkerHostProtocol) {
			return limit, needsUpdateError(host.Name, identity.WorkerHostProtocol, s.version)
		}
		if identity.WorkerHostCapacity != CapacityCapability {
			return limit, apierr.Conflict("WORKER_HOST_AUTO_LIMIT_UNSUPPORTED", "Update server "+host.Name+" to use auto limits", nil)
		}
		reading, err := readCapacity(ctx, c, false)
		if err != nil {
			return limit, apierr.Unavailable("WORKER_HOST_CAPACITY_UNAVAILABLE", "Could not measure server "+host.Name+": "+err.Error())
		}
		s.counts.of(host.Name).setCapacity(true, &reading, s.now())
	}
	return limit, nil
}

func invalidCapacitySetting(field, message string) error {
	return apierr.Invalid("WORKER_HOST_SETTINGS_INVALID", message, map[string]any{"field": field})
}

// CapacityView combines the last resource reading with its current auto policy assessment.
type CapacityView struct {
	Resources      domain.WorkerHostResources `json:"resources"`
	FootprintGB    float64                    `json:"footprintGB,omitempty"`
	PressureReason string                     `json:"pressureReason,omitempty" enum:"memory,floor,load"`
	AdmittedLimit  *int                       `json:"admittedLimit,omitempty" description:"Observed auto worker limit: live workers plus estimated room for new workers, before transient reservations. Absent without a usable auto capacity reading."`
}

// CapacityReading is the host resource sample and optional worker RSS measurements.
type CapacityReading struct {
	Resources domain.WorkerHostResources `json:"resources"`
	WorkerRSS map[string]uint64          `json:"workerRss,omitempty"`
}

type footprintSample struct {
	id  string
	rss uint64
	at  time.Time
}

func (l *liveCount) setCapacity(supported bool, reading *CapacityReading, now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.supportsCapacity = supported
	if reading == nil {
		l.resources = domain.WorkerHostResources{}
		return
	}
	l.resources = reading.Resources
	if len(reading.WorkerRSS) == 0 {
		return
	}
	l.footprints = slices.DeleteFunc(l.footprints, func(sample footprintSample) bool {
		return now.Sub(sample.at) >= footprintWindow || reading.WorkerRSS[sample.id] > 0
	})
	for id, rss := range reading.WorkerRSS {
		if rss > 0 {
			l.footprints = append(l.footprints, footprintSample{id: id, rss: rss, at: now})
		}
	}
	slices.SortFunc(l.footprints, func(a, b footprintSample) int {
		if order := a.at.Compare(b.at); order != 0 {
			return order
		}
		return cmp.Compare(a.id, b.id)
	})
	if len(l.footprints) > 31 {
		l.footprints = slices.Clone(l.footprints[len(l.footprints)-31:])
	}
}

func (l *liveCount) capacityView(limit domain.WorkerHostAutoLimit, now time.Time) (bool, *CapacityView) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.resources.Valid() {
		return l.supportsCapacity, nil
	}
	view := &CapacityView{Resources: l.resources}
	if l.supportsCapacity && limit.MemoryTarget > 0 {
		view.PressureReason = limit.PressureReason(l.resources)
		view.FootprintGB = footprintGB(limit, l.footprints, now)
	}
	return l.supportsCapacity, view
}

func observedWorkerLimit(limit domain.WorkerHostAutoLimit, resources domain.WorkerHostResources, estimate float64, live int) int {
	ceiling := math.MaxInt
	if limit.MaxWorkers > 0 {
		ceiling = limit.MaxWorkers
	}
	if live >= ceiling || limit.ResourceLimit(resources, estimate) != "" {
		return min(live, ceiling)
	}
	freeFloor := max(limit.TargetFreeGB(resources), limit.MinFreeGB)
	remainingGB := float64(resources.AvailableBytes)/domain.WorkerHostGB - estimate - freeFloor
	additional := 1 + math.Floor(remainingGB/estimate)
	if additional >= float64(ceiling-live) {
		return ceiling
	}
	return live + int(additional)
}

func footprintGB(limit domain.WorkerHostAutoLimit, samples []footprintSample, now time.Time) float64 {
	if limit.FootprintGB > 0 {
		return limit.FootprintGB
	}
	var rss []uint64
	for _, sample := range samples {
		if now.Sub(sample.at) < footprintWindow {
			rss = append(rss, sample.rss)
		}
	}
	if len(rss) < 3 {
		return domain.DefaultWorkerHostFootprintGB
	}
	slices.Sort(rss)
	return (float64(rss[len(rss)/2]) + float64(rss[(len(rss)-1)/2])) / (2 * domain.WorkerHostGB)
}

func readCapacity(ctx context.Context, c *client, sampleRSS bool) (CapacityReading, error) {
	path := capacityPath
	if sampleRSS {
		path += "?workerRss=true"
	}
	var reading CapacityReading
	if err := c.do(ctx, http.MethodGet, path, nil, nil, &reading); err != nil {
		return CapacityReading{}, err
	}
	if !reading.Resources.Valid() {
		return CapacityReading{}, fmt.Errorf("server returned an invalid capacity reading")
	}
	return reading, nil
}

type slotCapacity struct {
	free        int
	limit       int
	headroomGB  float64
	budgetGB    float64
	footprintGB float64
}

func (s *Service) availableSlots(ctx context.Context, c *client, host domain.WorkerHost, holders []SlotHolder, claims *hostSlots, self string) (slotCapacity, error) {
	limit := host.Settings.AutoLimit
	if limit.MemoryTarget == 0 || !c.autoLimit {
		fixed := workerLimitOf(host)
		starting := claims.inFlight(holders)
		if len(holders)+starting >= fixed {
			return slotCapacity{}, hostFullError(host.Name, fixed, holders, starting)
		}
		return slotCapacity{free: fixed - len(holders) - starting, limit: fixed}, nil
	}
	reading, err := readCapacity(ctx, c, false)
	if err != nil {
		return slotCapacity{}, apierr.Unavailable("WORKER_HOST_CAPACITY_UNAVAILABLE", "Could not measure server "+host.Name+": "+err.Error())
	}
	resources := reading.Resources
	count := s.counts.of(host.Name)
	count.mu.Lock()
	estimate := footprintGB(limit, count.footprints, s.now())
	count.mu.Unlock()

	holdsSlot := self != "" && slices.ContainsFunc(holders, func(holder SlotHolder) bool { return holder.ID == self })
	pending := len(claims.pending)
	var reservedGB float64
	for _, claim := range claims.pending {
		footprint := claim.footprintGB
		if footprint == 0 {
			footprint = estimate
		}
		reservedGB += footprint
	}
	reason := limit.ResourceLimit(resources, reservedGB+estimate)
	if limit.MaxWorkers > 0 && !holdsSlot && len(holders)+claims.inFlight(holders) >= limit.MaxWorkers {
		reason = "cap"
	}
	if reason != "" {
		return slotCapacity{}, capacityRefusal(host.Name, reason, resources, limit, estimate, reservedGB, pending, len(holders))
	}
	freeFloor := max(limit.TargetFreeGB(resources), limit.MinFreeGB)
	return slotCapacity{
		headroomGB:  float64(resources.AvailableBytes)/domain.WorkerHostGB - freeFloor - reservedGB,
		footprintGB: estimate,
		budgetGB:    float64(resources.TotalBytes)/domain.WorkerHostGB - freeFloor,
	}, nil
}

func capacityRefusal(host, reason string, r domain.WorkerHostResources, limit domain.WorkerHostAutoLimit, estimate, reservedGB float64, pending, live int) error {
	availableGB := float64(r.AvailableBytes) / domain.WorkerHostGB
	remainingGB := availableGB - reservedGB - estimate
	var detail string
	switch reason {
	case "memory":
		detail = fmt.Sprintf("%.2f GB available and %.2f GB would remain after reservations, below %.2f GB for the %g%% memory target", availableGB, remainingGB, limit.TargetFreeGB(r), limit.MemoryTarget)
	case "floor":
		detail = fmt.Sprintf("%.2f GB available and %.2f GB would remain after reservations, below the %.2f GB floor", availableGB, remainingGB, limit.MinFreeGB)
	case "load":
		detail = fmt.Sprintf("5-minute load per core is %.2f, at or above the %.2f limit", r.Load5/float64(r.CPUCount), limit.LoadPerCore)
		if r.Load5 < 0 {
			detail = "the 5-minute CPU load is unavailable"
		}
	case "cap":
		detail = fmt.Sprintf("the hard cap is %d workers", limit.MaxWorkers)
	}
	return apierr.Conflict("WORKER_HOST_AT_CAPACITY", fmt.Sprintf("Server %s is at capacity (%s).", host, detail),
		map[string]any{"host": host, "reason": reason, "resources": r, "autoLimit": limit, "starting": pending,
			"liveWorkers": live, "footprintGB": estimate, "reservedGB": reservedGB})
}

func (s *Service) checkCapacity(ctx context.Context, c *client, host domain.WorkerHost, supported bool) {
	count := s.counts.of(host.Name)
	if !supported {
		count.setCapacity(false, nil, s.now())
		return
	}
	limit := host.Settings.AutoLimit
	reading, err := readCapacity(ctx, c, limit.MemoryTarget > 0 && limit.FootprintGB == 0)
	if err != nil {
		count.setCapacity(true, nil, s.now())
		s.log.Debug("worker hosts: read capacity", "host", host.Name, "error", err)
		return
	}
	count.setCapacity(true, &reading, s.now())
	if limit.MemoryTarget == 0 || limit.MemoryPressureReason(reading.Resources) == "" {
		return
	}
	claims := s.slots.of(host.Name)
	claims.mu.Lock()
	defer claims.mu.Unlock()
	current, err := s.host(ctx, host.Name)
	if err != nil || current.Settings.AutoLimit != limit || current.HostID != host.HostID || current.URL != host.URL {
		return
	}
	var result struct {
		ParkedSessionID string `json:"parkedSessionId"`
	}
	if err := c.do(ctx, http.MethodPost, capacityPath+"/park", nil, limit, &result); err != nil {
		s.log.Debug("worker hosts: relieve capacity pressure", "host", host.Name, "error", err)
	} else if result.ParkedSessionID != "" {
		s.requestSync(host.Name, result.ParkedSessionID)
	}
}
