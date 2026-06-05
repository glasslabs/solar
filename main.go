//go:build wasip1

package main

import (
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/glasslabs/client-go"
	"github.com/pawal/go-hass"
)

// Config is the module configuration.
type Config struct {
	URL       string `json:"url"`
	Token     string `json:"token"`
	SensorIDs struct {
		Load          string `json:"load"`
		PV            string `json:"pv"`
		Battery       string `json:"battery"`
		BatterySoC    string `json:"batterySoC"`
		Grid          string `json:"grid"`
		GridFrequency string `json:"gridFrequency"`
	} `json:"sensorIds"`
	Battery struct {
		Warning int `json:"warning"`
		Low     int `json:"low"`
	} `json:"battery"`
	MaxWatts int `json:"maxWatts"`
}

// NewConfig creates a default configuration for the module.
func NewConfig() *Config {
	return &Config{MaxWatts: 10000}
}

var (
	mod *client.Module
	log *client.Logger
	cfg *Config

	mu         sync.Mutex
	loadW      float64
	pvW        float64
	battW      float64
	battSoCPct float64
	gridW      float64
	gridHz     float64

	renderMu      sync.Mutex
	lastRender    time.Time
	renderPending bool
)

func main() {
	log = client.NewLogger()

	var err error
	mod, err = client.NewModule()
	if err != nil {
		log.Error("Could not create module", "error", err.Error())
		return
	}

	cfg = NewConfig()
	if err = mod.ParseConfig(cfg); err != nil {
		log.Error("Could not parse config", "error", err.Error())
		return
	}

	log.Info("Module ready", "module", mod.Name())

	render()

	for {
		ha := hass.NewAccess(cfg.URL, "")
		ha.SetBearerToken(cfg.Token)

		if err = ha.CheckAPI(); err != nil {
			log.Error("Could not connect to Home Assistant", "error", err.Error())
			time.Sleep(10 * time.Second)
			continue
		}

		if err = syncStates(ha); err != nil {
			log.Error("Could not sync states", "error", err.Error())
			time.Sleep(10 * time.Second)
			continue
		}

		if err = listenStates(ha); err != nil {
			log.Error("State listener error", "error", err.Error())
		}

		time.Sleep(5 * time.Second)
	}
}

func syncStates(ha *hass.Access) error {
	states, err := ha.FilterStates("sensor")
	if err != nil {
		return fmt.Errorf("getting states: %w", err)
	}

	mu.Lock()
	for _, state := range states {
		updateState(state.EntityID, state.State)
	}
	mu.Unlock()

	scheduleRender()
	return nil
}

func listenStates(ha *hass.Access) error {
	l, err := ha.ListenEvents()
	if err != nil {
		return fmt.Errorf("calling listen: %w", err)
	}
	defer func() { _ = l.Close() }()

	for {
		event, err := l.NextStateChanged()
		if err != nil {
			return fmt.Errorf("listening for event: %w", err)
		}

		if event.EventType != "state_changed" {
			continue
		}
		if strings.TrimSuffix(strings.SplitAfter(event.Data.EntityID, ".")[0], ".") != "sensor" {
			continue
		}

		mu.Lock()
		changed := updateState(event.Data.EntityID, event.Data.NewState.State)
		mu.Unlock()

		if changed {
			scheduleRender()
		}
	}
}

// updateState updates the internal state for the given entity.
// Returns true if a relevant entity was updated.
// mu must be held by the caller.
func updateState(id, state string) bool {
	f, err := strconv.ParseFloat(state, 64)
	if err != nil {
		return false
	}

	switch id {
	case cfg.SensorIDs.Load:
		loadW = f
	case cfg.SensorIDs.PV:
		pvW = f
	case cfg.SensorIDs.Battery:
		battW = f
	case cfg.SensorIDs.BatterySoC:
		battSoCPct = f
	case cfg.SensorIDs.Grid:
		gridW = f
	case cfg.SensorIDs.GridFrequency:
		gridHz = f
	default:
		return false
	}
	return true
}

const (
	// warningIconD is the SVG path d-string for the grid-disconnect warning triangle icon.
	//nolint:lll
	warningIconD = "M 35.5246 29.8246 L 19.8005 3.7476 c -0.3974 -0.659 -1.1109 -1.062 -1.8805 -1.062 c -0.7696 0 -1.4832 0.4029 -1.8805 1.062 L 0.3154 29.8246 c -0.4089 0.6783 -0.421 1.5242 -0.0316 2.2138 c 0.3895 0.6896 1.1201 1.1161 1.9121 1.1161 h 31.4481 c 0.792 0 1.5226 -0.4265 1.9121 -1.1161 C 35.9456 31.3488 35.9335 30.5029 35.5246 29.8246 z M 22.5178 19.5906 l -5.911 8.0822 c -0.1345 0.1839 -0.379 0.2493 -0.5873 0.1571 c -0.2083 -0.0922 -0.3244 -0.317 -0.2787 -0.5403 l 1.2289 -6.0082 H 13.9384 c -0.2927 0 -0.5605 -0.1644 -0.6929 -0.4254 c -0.1324 -0.261 -0.1071 -0.5743 0.0657 -0.8105 l 5.911 -8.0823 c 0.1345 -0.1839 0.379 -0.2493 0.5873 -0.1571 c 0.2084 0.0922 0.3244 0.317 0.2787 0.5403 l -1.2289 6.0082 h 3.0313 c 0.2927 0 0.5605 0.1644 0.6929 0.4254 C 22.716 19.041 22.6906 19.3544 22.5178 19.5906 z"

	// batteryIconD is the SVG path d-string for the horizontal battery icon (24×24 grid, fill-based).
	// Solid white body (CW) with terminal prongs (CW) and +/− symbols as dark cutouts (CCW).
	//nolint:lll
	batteryIconD = "M2,7 H22 V19 H2 Z M6.25,5 H7.75 V7 H6.25 Z M16.25,5 H17.75 V7 H16.25 Z M5.5,12.25 V13.75 H10.5 V12.25 H5.5 Z M7.25,10.5 V15.5 H8.75 V10.5 H7.25 Z M13.5,12.25 V13.75 H18.5 V12.25 H13.5 Z"

	renderInterval = time.Second / 2
)

// scheduleRender throttles render calls to at most once per second.
// If called within the cooldown window a single deferred render is scheduled
// so the most recent state is always eventually displayed.
func scheduleRender() {
	renderMu.Lock()
	now := time.Now()
	if now.Sub(lastRender) >= renderInterval {
		lastRender = now
		renderMu.Unlock()
		render()
		return
	}
	if !renderPending {
		renderPending = true
		remaining := renderInterval - now.Sub(lastRender)
		go func() {
			time.Sleep(remaining)
			renderMu.Lock()
			renderPending = false
			lastRender = time.Now()
			renderMu.Unlock()
			render()
		}()
	}
	renderMu.Unlock()
}

func render() {
	maxW := float64(cfg.MaxWatts)
	if maxW == 0 {
		maxW = 10000
	}

	mu.Lock()
	l := loadW
	p := pvW
	b := battW
	soc := battSoCPct
	g := gridW
	hz := gridHz
	mu.Unlock()

	loadPct := l / maxW * 100
	pvPct := p / maxW * 100
	battPct := b / maxW * 100
	gridPct := g / maxW * 100

	socColor := "#5794f2"
	if cfg.Battery.Low > 0 && soc <= float64(cfg.Battery.Low) {
		socColor = "#f2495c"
	} else if cfg.Battery.Warning > 0 && soc <= float64(cfg.Battery.Warning) {
		socColor = "#ff9830"
	}

	// Solar active arc spans 144° (= 40% of 360°), starting at -90° (top of circle).
	const arcSpan = 144.0

	ops := []client.DrawOp{
		// Background track arc: starts at 123°, sweeps ~294° (640.82/785.40 * 360).
		client.NewArc(150, 150, 125, 129, 280.8, 45, "#282828"),
		// Progress rings.
		client.NewArc(150, 150, 140, -90, arcSweep(loadPct, arcSpan), 5, "#73bf69"),
		client.NewArc(150, 150, 130, -90, arcSweep(pvPct, arcSpan), 5, "#ff9830"),
		client.NewArc(150, 150, 120, -90, arcSweep(battPct, arcSpan), 5, "#5794f2"),
		client.NewArc(150, 150, 110, -90, arcSweep(gridPct, arcSpan), 5, "#f2495c"),
	}

	// Grid-disconnect warning icon (conditional).
	if hz < 10 {
		ops = append(ops, client.NewPath(130, 185, 1.0, warningIconD, "#f2495c"))
	}

	// SoC arc in the bottom gap: background fills the gap with ~10° padding each side,
	// fill arc grows CCW from 118° proportional to SoC. Battery icon sits above the arc.
	ops = append(ops,
		client.NewArc(150, 150, 125, 108, -38, 40, "#1e1e1e"),
		client.NewArc(150, 150, 125, 108, arcSweep(soc, 38), 20, socColor),
		client.NewPath(138, 220, 1.0, batteryIconD, "#ffffff"),
		client.NewLabel(150, 276, "middle",
			client.NewRun(fmt.Sprintf("%d%%", int(soc)),
				client.WithRunFontSize(15),
				client.WithRunColor("#ffffff"),
			),
		),
	)

	// Center load value: integer . decimal kW.
	ops = append(ops,
		client.NewLabel(150, 150, "middle",
			client.NewRun(strconv.Itoa(int(l/1000)),
				client.WithRunFontSize(70),
				client.WithRunColor("#ffffff"),
			),
			client.NewRun(fmt.Sprintf(".%02d", (int(l)%1000)/10),
				client.WithRunFontSize(45),
				client.WithRunBaselineShift(22),
				client.WithRunColor("#ffffff"),
			),
			client.NewRun("kW",
				client.WithRunFontSize(20),
				client.WithRunBaselineShift(44),
				client.WithRunColor("#ffffff"),
			),
		),
	)

	mod.Render(client.NewCanvas(300, 300, ops...))
}

// arcSweep converts pct (0–100) to a clockwise sweep angle in degrees over the given span.
func arcSweep(pct, spanDegrees float64) float32 {
	return -1 * float32(pct/100.0*spanDegrees)
}
