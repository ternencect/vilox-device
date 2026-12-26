package providers

import (
	"context"
	"errors"
	"fmt"
	"github.com/vilox-io/vilox-device/contracts"
	"io"
	"os"
	"os/exec"
	"sort"
	"sync"
	"time"
)

type PrepareError struct {
	Code         string
	BeforeEffect bool
	Cause        error
}

func (e *PrepareError) Error() string { return e.Code }
func (e *PrepareError) Unwrap() error { return e.Cause }

type NativeBootstrap struct {
	DeviceID      string   `json:"deviceId"`
	PreparationID string   `json:"preparationId"`
	Port          int      `json:"port"`
	ListenHost    string   `json:"listenHost"`
	SystemApps    []string `json:"systemApps"`
	CommandScript string   `json:"commandScript,omitempty"`
}

// NewBootstrap configures one native executor over its platform debug carrier.
func NewBootstrap(device, preparation, listen string, port int, apps []string) NativeBootstrap {
	return NativeBootstrap{DeviceID: device, PreparationID: preparation, Port: port, ListenHost: listen, SystemApps: apps}
}

type managedChild struct {
	Command       *exec.Cmd
	Done          chan struct{}
	Reaped        chan struct{}
	WaitError     error
	ObserverError error
}

const (
	// interruptGrace bounds polite shutdown after the interrupt signal.
	interruptGrace = 5 * time.Second
	// outputDrainBound bounds Wait's pipe drain after the host process is
	// reaped. A launcher such as xcodebuild can leave a helper holding the
	// inherited output pipes, which would otherwise stall Wait — and with it
	// Done — for the helper's whole lifetime. It must stay below exitBound so
	// a slow drain cannot be mistaken for a launcher that failed to exit.
	outputDrainBound = 1 * time.Second
	// exitBound bounds process reap plus the exit observer receipt after
	// Process.Kill.
	exitBound = 2 * time.Second
)

type ManagedProcesses struct {
	mu       sync.Mutex
	children map[string]*managedChild
}

func NewProcesses() *ManagedProcesses { return &ManagedProcesses{children: map[string]*managedChild{}} }
func (m *ManagedProcesses) Start(key, tool string, args []string) error {
	return m.StartObserved(key, tool, args, io.Discard, io.Discard, nil)
}

// StartObserved uses the same ownership as Start. Wait drains both writers
// (bounded by WaitDelay) before the observer runs; its receipt must finish
// before Done is published. Reaped publishes the host process exit alone, so
// a reaped child whose observer is still finishing is never reported as a
// process that failed to exit.
// An observer failure retains the exited child so a later cleanup cannot
// mistake the missing receipt for a successful exit.
func (m *ManagedProcesses) StartObserved(key, tool string, args []string, stdout, stderr io.Writer, onExit func(error) error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, exists := m.children[key]; exists {
		return errors.New("OWNED_PREPARATION_PROCESS_EXISTS")
	}
	cmd := exec.Command(tool, args...)
	cmd.Stdin = nil
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	cmd.WaitDelay = outputDrainBound
	if e := cmd.Start(); e != nil {
		return e
	}
	child := &managedChild{Command: cmd, Done: make(chan struct{}), Reaped: make(chan struct{})}
	m.children[key] = child
	go func() {
		child.WaitError = cmd.Wait()
		close(child.Reaped)
		if onExit != nil {
			child.ObserverError = onExit(child.WaitError)
		}
		m.mu.Lock()
		if m.children[key] == child && child.ObserverError == nil {
			delete(m.children, key)
		}
		close(child.Done)
		m.mu.Unlock()
	}()
	return nil
}

// ExitSignal observes only the exact retained child. Callers must already own
// its launch receipt; a missing host child does not prove native termination.
// Once obtained, the signal stays tied to that child across map removal.
func (m *ManagedProcesses) ExitSignal(key string) <-chan struct{} {
	m.mu.Lock()
	defer m.mu.Unlock()
	if child := m.children[key]; child != nil {
		return child.Done
	}
	done := make(chan struct{})
	close(done)
	return done
}

type stopTarget struct {
	key   string
	child *managedChild
}

// This proves only exit of the owned host process; native termination requires a separate proof.
func (m *ManagedProcesses) StopAndWait(ctx context.Context, key string) error {
	m.mu.Lock()
	child := m.children[key]
	m.mu.Unlock()
	if child == nil {
		return nil
	}
	select {
	case <-child.Done:
		return child.ObserverError
	default:
	}
	stopChildren(ctx, []stopTarget{{child: child}})
	return stoppedResult(child)
}

// StopAll stops every child started by this Engine process. Interrupts reach
// every child before any wait begins so concurrent launchers share one grace
// window; results still come back in sorted key order, and each error names
// the exact retained child that failed to stop.
func (m *ManagedProcesses) StopAll(ctx context.Context) error {
	m.mu.Lock()
	targets := make([]stopTarget, 0, len(m.children))
	for key, child := range m.children {
		targets = append(targets, stopTarget{key: key, child: child})
	}
	m.mu.Unlock()
	sort.Slice(targets, func(i, j int) bool { return targets[i].key < targets[j].key })
	pending := make([]stopTarget, 0, len(targets))
	for _, target := range targets {
		select {
		case <-target.child.Done:
		default:
			pending = append(pending, target)
		}
	}
	stopChildren(ctx, pending)
	var joined []error
	for _, target := range targets {
		if err := stoppedResult(target.child); err != nil {
			joined = append(joined, fmt.Errorf("%s: %w", target.key, err))
		}
	}
	return errors.Join(joined...)
}

// stopChildren signals every live child before waiting, then applies the
// shared interrupt grace, kill, and bounded reap phases to all of them. The
// shared windows close via context Done, so one stuck child can neither
// consume the bound nor leave later children blocked on a spent timer.
// Callers read the outcome per child through stoppedResult; the targets
// slice keeps the snapshot children referenced even if an observer removes
// one from the map while a stop is underway.
func stopChildren(ctx context.Context, targets []stopTarget) {
	if len(targets) == 0 {
		return
	}
	for _, target := range targets {
		_ = target.child.Command.Process.Signal(os.Interrupt)
	}
	grace, stopGrace := context.WithTimeout(ctx, interruptGrace)
	defer stopGrace()
	for _, target := range targets {
		select {
		case <-target.child.Done:
		case <-grace.Done():
		}
	}
	// The exact retained host child may ignore SIGINT (for example while
	// Xcode gathers diagnostics). Only a host process still unreaped gets
	// SIGKILL; a reaped child whose observer is still finishing needs no
	// signal. Bound shutdown without inferring that any separate native
	// executor stopped along with this launcher.
	for _, target := range targets {
		select {
		case <-target.child.Reaped:
		default:
			_ = target.child.Command.Process.Kill()
		}
	}
	exit, stopExit := context.WithTimeout(context.Background(), exitBound)
	defer stopExit()
	for _, target := range targets {
		select {
		case <-target.child.Done:
		case <-exit.Done():
		}
	}
}

// stoppedResult classifies a child's final state after the bounded phases.
// Reaped proves the host process itself was reaped; Done adds the observer's
// receipt. A reaped child whose observer has not finished is not reported as
// still running.
func stoppedResult(child *managedChild) error {
	select {
	case <-child.Done:
		return child.ObserverError
	default:
	}
	select {
	case <-child.Reaped:
		if child.WaitError != nil {
			return fmt.Errorf("owned launcher exited but its exit observer did not finish: %w", child.WaitError)
		}
		return errors.New("owned launcher exited but its exit observer did not finish")
	default:
	}
	return errors.New("owned launcher did not exit after termination")
}

// RuntimeCapabilities describes operations exposed by this pinned native runtime
// and its official platform adapter. Availability never records a test verdict.
func RuntimeCapabilities(platform string, native map[string]contracts.Capability) map[string]contracts.Capability {
	out := map[string]contracts.Capability{}
	for _, op := range []string{"observe", "tap", "longPress", "doubleTap", "type", "key", "swipe", "gesture", "drag", "pinch", "act", "background", "launch", "activate", "terminate"} {
		cap := contracts.Capability{Operation: op, Status: "unsupported", Basis: "operation is not exposed by the current native SDK runtime", CertaintyMode: "native_rpc", ProtocolVersion: contracts.NativeProtocolVersion}
		if reported, ok := native[op]; ok && reported.Operation == op && reported.ProtocolVersion == contracts.NativeProtocolVersion && reported.CertaintyMode == "native_rpc" && (reported.Status == "available" || reported.Status == "needs_setup" || reported.Status == "unsupported") {
			cap = reported
		}
		cap.ProbedAt = time.Now().UTC().Format(time.RFC3339Nano)
		out[op] = cap
	}
	toolOps := []string{"install", "reset.reinstall"}
	if platform == "android" {
		toolOps = append(toolOps, "reset.app-data")
	}
	if platform == "harmony" {
		toolOps = append(toolOps, "terminate")
	}
	for _, op := range toolOps {
		out[op] = contracts.Capability{Operation: op, Status: "available", Basis: "official platform adapter is prepared; each dispatch must return its own matching completion receipt", CertaintyMode: "verified_tool_receipt", ProtocolVersion: contracts.ProtocolVersion, ProbedAt: time.Now().UTC().Format(time.RFC3339Nano)}
	}
	return out
}
