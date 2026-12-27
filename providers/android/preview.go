package android

import (
	"context"
	"errors"
	"fmt"
	"github.com/vilox-io/vilox-device/contracts"
	"github.com/vilox-io/vilox-device/providers"
	"math/rand/v2"
	"net"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

type previewConn struct {
	net.Conn
	closeExtra func() error
	closed     chan struct{}
	once       sync.Once
	mu         sync.Mutex
	closeErr   error
}

func (c *previewConn) Close() error {
	c.once.Do(func() {
		c.mu.Lock()
		c.closeErr = errors.Join(c.Conn.Close(), c.closeExtra())
		c.mu.Unlock()
		close(c.closed)
	})
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.closeErr
}

func (p *Provider) Video(ctx context.Context, d contracts.Device, artifact string) (result *providers.VideoReader, resultErr error) {
	info, err := os.Stat(artifact)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("preview server artifact is not a regular file")
	}
	transport, err := p.transport(d)
	if err != nil {
		return nil, err
	}
	scid := fmt.Sprintf("%08x", rand.Uint32()&0x7fffffff)
	socket := "localabstract:scrcpy_" + scid
	remote := "/data/local/tmp/dev.vilox.mobile.scrcpy-" + scid
	processKey := "preview/" + d.DeviceID + "/" + scid
	port := 0
	cleanup := func() error {
		stop, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		closeErr := p.Registry.Processes.StopAndWait(stop, processKey)
		var forwardErr error
		if port != 0 {
			_, forwardErr = transport.run(stop, []string{"forward", "--remove", "tcp:" + strconv.Itoa(port)}, 3*time.Second)
		}
		_, err := transport.shell(stop, []string{"rm", "-f", remote})
		return errors.Join(closeErr, forwardErr, err)
	}
	closeOnFailure := cleanup
	defer func() {
		if resultErr != nil {
			resultErr = errors.Join(resultErr, closeOnFailure())
		}
	}()
	if _, err = transport.run(ctx, []string{"push", artifact, remote}, 30*time.Second); err != nil {
		return nil, err
	}
	portBytes, err := transport.run(ctx, []string{"forward", "tcp:0", socket}, 30*time.Second)
	if err != nil {
		return nil, err
	}
	allocated, err := strconv.Atoi(strings.TrimSpace(string(portBytes)))
	if err != nil || allocated < 1024 || allocated > 65535 || allocated == 8899 {
		return nil, errors.New("invalid preview forward port")
	}
	port = allocated
	id, err := transport.currentID(ctx)
	if err != nil {
		return nil, err
	}
	args := []string{"-t", id, "shell", "CLASSPATH=" + remote, "app_process", "/", "com.genymobile.scrcpy.Server", "5.0.1", "scid=" + scid, "tunnel_forward=true", "video=true", "video_codec=h264", "audio=false", "control=false", "power_on=false", "show_touches=false", "stay_awake=false", "clipboard_autosync=false", "cleanup=false", "max_size=1280", "max_fps=30", "send_device_meta=true", "send_stream_meta=true", "send_frame_meta=true", "send_dummy_byte=true"}
	if err = p.Registry.Processes.Start(processKey, p.Tool, args); err != nil {
		return nil, err
	}
	var conn net.Conn
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		conn, err = (&net.Dialer{Timeout: 300 * time.Millisecond}).DialContext(ctx, "tcp", "127.0.0.1:"+strconv.Itoa(port))
		if err == nil {
			break
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
	if conn == nil {
		return nil, errors.New("preview connection unavailable")
	}
	sizeCtx, stopSize := context.WithCancel(ctx)
	owned := &previewConn{Conn: conn, closeExtra: func() error {
		stopSize()
		return cleanup()
	}, closed: make(chan struct{})}
	closeOnFailure = owned.Close
	// Closing the preview also ends this watcher when its caller owns a longer
	// lived context. Cancellation must interrupt the initial stream handshake too.
	go func() {
		select {
		case <-ctx.Done():
			_ = owned.Close()
		case <-owned.closed:
		}
	}()
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	reader, err := providers.NewVideoReader(owned)
	if err != nil {
		return nil, err
	}
	_ = conn.SetReadDeadline(time.Time{})
	// Read from the scrcpy launch transport itself. A replacement handle
	// cannot supply geometry for a still-buffered frame from this stream.
	reader.ResolveInputSize = func(width, height int) (int, int) {
		raw, err := providers.Run(sizeCtx, shellCommand(transport, id, []string{"wm", "size"}, 3*time.Second))
		if err != nil {
			return 0, 0
		}
		return previewInputSize(string(raw), width, height)
	}
	return reader, nil
}

var screenSize = regexp.MustCompile(`^(Physical|Override) size: ([1-9][0-9]{0,4})x([1-9][0-9]{0,4})$`)

// wm size reports the natural orientation. Use the current override, and
// orient it like this session. Allow only rounding of the encoded short edge
// to the nearest multiple of eight; a different aspect is not touchable.
func previewInputSize(raw string, width, height int) (int, int) {
	lines := strings.Split(strings.TrimSpace(strings.ReplaceAll(raw, "\r\n", "\n")), "\n")
	if len(lines) > 2 {
		return 0, 0
	}
	var x, y int
	for i, line := range lines {
		match := screenSize.FindStringSubmatch(line)
		if match == nil || (i == 0) != (match[1] == "Physical") {
			return 0, 0
		}
		x, _ = strconv.Atoi(match[2])
		y, _ = strconv.Atoi(match[3])
		if x > 16384 || y > 16384 {
			return 0, 0
		}
	}
	if (width > height) != (x > y) {
		x, y = y, x
	}
	if width > x || height > y || (width == height) != (x == y) {
		return 0, 0
	}
	delta := width*y - height*x
	if delta != 0 && (min(width, height)%8 != 0 || max(delta, -delta) > 4*max(x, y)) {
		return 0, 0
	}
	return x, y
}
