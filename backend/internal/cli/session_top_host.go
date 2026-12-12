package cli

import (
	"fmt"
	"io"
	"strings"
	"text/tabwriter"

	"github.com/aoagents/agent-orchestrator/backend/internal/procmem"
)

// systemMemoryDTO mirrors controllers.SystemMemoryResponse: the host
// readings the usage memory reader already takes for the board's pressure
// light, shared through its cache.
type systemMemoryDTO struct {
	TotalBytes      uint64  `json:"totalBytes"`
	AvailableBytes  uint64  `json:"availableBytes"`
	SwapTotalBytes  uint64  `json:"swapTotalBytes"`
	SwapUsedBytes   uint64  `json:"swapUsedBytes"`
	SwapBytesPerSec float64 `json:"swapBytesPerSec"`
	SwapMeasured    bool    `json:"swapMeasured"`
	CPUCount        int     `json:"cpuCount"`
	Load1           float64 `json:"load1"`
	PressureRaw     float64 `json:"pressureRaw"`
	PressureSource  string  `json:"pressureSource"`
	PressureLevel   string  `json:"pressureLevel"`
}

// sessionTopHost is the machine's load, shown above the per-session list.
// Every reading is nil when the daemon could not take it (no host reading on
// this platform, no load average on Windows, no earlier sample for the swap
// rate): a missing reading must never read as a genuine zero.
type sessionTopHost struct {
	PressureLevel  *string  `json:"pressureLevel"`
	PressureSource *string  `json:"pressureSource"`
	PressureRaw    *float64 `json:"pressureRaw"`
	AvailableBytes *uint64  `json:"availableBytes"`
	TotalBytes     *uint64  `json:"totalBytes"`
	CPUCount       *int     `json:"cpuCount"`
	Load1          *float64 `json:"load1"`
	LoadPerCore    *float64 `json:"loadPerCore"`
	// SwapBytesPerSec is how fast pages moved to or from swap since the
	// daemon's previous reading. Sustained non-zero means the machine swaps.
	SwapBytesPerSec *float64 `json:"swapBytesPerSec"`
	SwapUsedBytes   *uint64  `json:"swapUsedBytes"`
	SwapTotalBytes  *uint64  `json:"swapTotalBytes"`
	// LiveSessions counts the listed sessions whose process tree is running.
	LiveSessions int `json:"liveSessions"`
	// ParkedSessions counts the listed sessions that are parked: their agent
	// is stopped and holds no memory until something wakes it.
	ParkedSessions int `json:"parkedSessions"`
}

// sessionTopWorkerHost is one paired server's slot usage as of its last
// check: LiveWorkers of WorkerLimit slots are taken.
type sessionTopWorkerHost struct {
	Name        string              `json:"name"`
	State       string              `json:"state"`
	LiveWorkers int                 `json:"liveWorkers"`
	WorkerLimit int                 `json:"workerLimit"`
	LimitMode   string              `json:"limitMode,omitempty"`
	Capacity    *workerHostCapacity `json:"capacity,omitempty"`
}

func newSessionTopWorkerHosts(hosts []workerHostView) []sessionTopWorkerHost {
	out := make([]sessionTopWorkerHost, 0, len(hosts))
	for _, h := range hosts {
		out = append(out, sessionTopWorkerHost{Name: h.Name, State: h.State, LiveWorkers: h.LiveWorkers, WorkerLimit: h.WorkerLimit, LimitMode: h.LimitMode, Capacity: h.Capacity})
	}
	return out
}

func newSessionTopHost(sys *systemMemoryDTO, entries []sessionTopEntry) sessionTopHost {
	host := sessionTopHost{}
	for _, e := range entries {
		if e.RSSBytes != nil {
			host.LiveSessions++
		}
		if e.Parked != nil {
			host.ParkedSessions++
		}
	}
	if sys == nil {
		return host
	}
	level := sys.PressureLevel
	if level == "" && sys.PressureSource != "" {
		// A daemon from before pressureLevel: judge it the same way.
		level = procmem.PressureLevel(sys.PressureRaw, sys.PressureSource)
	}
	if level != "" {
		host.PressureLevel = &level
		source, raw := sys.PressureSource, sys.PressureRaw
		host.PressureSource, host.PressureRaw = &source, &raw
	}
	if sys.TotalBytes > 0 {
		total, avail := sys.TotalBytes, sys.AvailableBytes
		host.TotalBytes, host.AvailableBytes = &total, &avail
	}
	if sys.CPUCount > 0 {
		cpus := sys.CPUCount
		host.CPUCount = &cpus
	}
	// Load1 is -1 where the platform has no load average (Windows).
	if sys.Load1 >= 0 {
		load := sys.Load1
		host.Load1 = &load
		if sys.CPUCount > 0 {
			perCore := sys.Load1 / float64(sys.CPUCount)
			host.LoadPerCore = &perCore
		}
	}
	if sys.SwapMeasured {
		rate := sys.SwapBytesPerSec
		host.SwapBytesPerSec = &rate
	}
	if sys.TotalBytes > 0 {
		used, total := sys.SwapUsedBytes, sys.SwapTotalBytes
		host.SwapUsedBytes, host.SwapTotalBytes = &used, &total
	}
	return host
}

const hostUnavailable = "unavailable"

// writeSessionTopHost prints the host summary block, then a blank line. A
// SERVERS row lists each paired worker host's slots when there are any.
func writeSessionTopHost(out io.Writer, host sessionTopHost, servers []sessionTopWorkerHost) error {
	pressure := hostUnavailable
	if host.PressureLevel != nil {
		pressure = fmt.Sprintf("%s (%s %g)", *host.PressureLevel, *host.PressureSource, *host.PressureRaw)
	}
	memory := hostUnavailable
	if host.TotalBytes != nil {
		memory = fmt.Sprintf("%s available of %s", formatBytes(*host.AvailableBytes), formatBytes(*host.TotalBytes))
	}
	load := hostUnavailable
	if host.LoadPerCore != nil {
		load = fmt.Sprintf("%.2f per core (%.2f over %d cores)", *host.LoadPerCore, *host.Load1, *host.CPUCount)
	}
	swap := hostUnavailable
	if host.SwapBytesPerSec != nil {
		swap = formatBytes(uint64(*host.SwapBytesPerSec)) + "/s"
	}
	if host.SwapTotalBytes != nil && *host.SwapTotalBytes > 0 {
		if host.SwapBytesPerSec == nil {
			swap = "rate " + hostUnavailable
		}
		swap += fmt.Sprintf(" (%s of %s used)", formatBytes(*host.SwapUsedBytes), formatBytes(*host.SwapTotalBytes))
	}
	sessions := fmt.Sprintf("%d live", host.LiveSessions)
	if host.ParkedSessions > 0 {
		sessions += fmt.Sprintf(", %d parked", host.ParkedSessions)
	}
	rows := [][2]string{
		{"PRESSURE", pressure},
		{"MEMORY", memory},
		{"LOAD", load},
		{"SWAP", swap},
		{"SESSIONS", sessions},
	}
	if len(servers) > 0 {
		slots := make([]string, 0, len(servers))
		for _, s := range servers {
			workers := fmt.Sprintf("%d of %d slots", s.LiveWorkers, s.WorkerLimit)
			if s.LimitMode == "auto" {
				workers = fmt.Sprintf("%d workers (auto)", s.LiveWorkers)
			}
			detail := fmt.Sprintf("%s %s (%s)", s.Name, workers, workerHostStateLabel(s.State))
			if s.Capacity != nil {
				detail += ", " + s.Capacity.describe()
			}
			slots = append(slots, detail)
		}
		rows = append(rows, [2]string{"SERVERS", strings.Join(slots, ", ")})
	}
	table := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	for _, row := range rows {
		if _, err := fmt.Fprintf(table, "%s\t%s\n", row[0], row[1]); err != nil {
			return err
		}
	}
	if err := table.Flush(); err != nil {
		return err
	}
	_, err := fmt.Fprintln(out)
	return err
}
