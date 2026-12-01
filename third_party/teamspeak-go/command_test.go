package teamspeak

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/honeybbq/teamspeak-go/commands"
)

func TestHandleCommandLines_Empty(t *testing.T) {
	c := newTestClient(t)
	// Must not panic.
	c.handleCommandLines("")
}

func TestHandleCommandLines_NewlineSeparated(t *testing.T) {
	c := newTestClient(t)
	// Two lines: an error line with a return_code + one notify.
	// We only care that neither path panics and notify fires.
	entered := make(chan struct{}, 2)
	c.OnClientEnter(func(_ ClientInfo) { entered <- struct{}{} })
	c.rebuildMiddlewareChains()

	line1 := "notifycliententerview clid=1 client_nickname=A" +
		" ctid=1 client_type=0 client_servergroups= client_unique_identifier=x"
	line2 := "notifycliententerview clid=2 client_nickname=B" +
		" ctid=1 client_type=0 client_servergroups= client_unique_identifier=y"
	c.handleCommandLines(line1 + "\n" + line2)

	for i := range 2 {
		select {
		case <-entered:
		case <-time.After(time.Second):
			t.Errorf("notify not fired for line %d", i)
		}
	}
}

func TestHandleCommandLines_NullByteSeparated(t *testing.T) {
	c := newTestClient(t)
	entered := make(chan struct{}, 1)
	c.OnClientEnter(func(_ ClientInfo) { entered <- struct{}{} })
	c.rebuildMiddlewareChains()

	line := "notifycliententerview clid=3 client_nickname=C" +
		" ctid=1 client_type=0 client_servergroups= client_unique_identifier=z"
	c.handleCommandLines(line + "\x00")

	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Error("notify not fired")
	}
}

func TestHandleCommand_Notify_Routed(t *testing.T) {
	c := newTestClient(t)
	entered := make(chan struct{}, 1)
	c.OnClientEnter(func(_ ClientInfo) { entered <- struct{}{} })
	c.rebuildMiddlewareChains()

	line := "notifycliententerview clid=4 client_nickname=D" +
		" ctid=1 client_type=0 client_servergroups= client_unique_identifier=d"
	c.handleCommand(line)

	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Error("notification not routed")
	}
}

func TestHandleCommand_Error_NoReturnCode_NoResolve(t *testing.T) {
	c := newTestClient(t)
	rc, ch := c.cmdTrack.register()

	// error without a matching return_code should not resolve our tracker.
	c.handleCommand("error id=1 msg=fail")

	select {
	case <-ch:
		t.Error("should not resolve for error without matching return_code")
	case <-time.After(50 * time.Millisecond):
	}
	c.cmdTrack.unregister(rc)
}

func TestHandleCommand_Error_WithReturnCode_Resolves(t *testing.T) {
	c := newTestClient(t)
	rc, ch := c.cmdTrack.register()

	c.handleCommand("error id=0 msg=ok return_code=" + mustUint32Str(rc))

	select {
	case result := <-ch:
		if result.Err != nil {
			t.Errorf("expected nil error, got %v", result.Err)
		}
	case <-time.After(time.Second):
		t.Error("command not resolved")
	}
}

func TestHandleCommand_Error_NonZeroID_ReturnsError(t *testing.T) {
	c := newTestClient(t)
	rc, ch := c.cmdTrack.register()

	c.handleCommand("error id=256 msg=notfound return_code=" + mustUint32Str(rc))

	select {
	case result := <-ch:
		if result.Err == nil {
			t.Error("expected non-nil error for id=256")
		}
		if !strings.Contains(result.Err.Error(), "notfound") {
			t.Errorf("unexpected error: %v", result.Err)
		}
	case <-time.After(time.Second):
		t.Error("command not resolved")
	}
}

func TestHandleCommand_DataCollectedBeforeError(t *testing.T) {
	c := newTestClient(t)
	rc, ch := c.cmdTrack.register()

	// In the real TeamSpeak flow, data rows arrive before the "error" response.
	c.handleCommand("somedata key=val")
	c.handleCommand("error id=0 msg=ok return_code=" + mustUint32Str(rc))

	select {
	case result := <-ch:
		if len(result.Data) != 1 || result.Data[0]["key"] != "val" {
			t.Errorf("unexpected data: %v", result.Data)
		}
	case <-time.After(time.Second):
		t.Error("not resolved")
	}
}

func TestHandleCommand_UnknownCommand_CollectsAsData(t *testing.T) {
	c := newTestClient(t)
	rc, ch := c.cmdTrack.register()

	c.handleCommand("unknowncmd foo=bar baz=qux")
	c.handleCommand("error id=0 msg=ok return_code=" + mustUint32Str(rc))

	select {
	case result := <-ch:
		if len(result.Data) != 1 {
			t.Fatalf("expected 1 data row, got %d", len(result.Data))
		}
		if result.Data[0]["foo"] != "bar" {
			t.Errorf("unexpected foo: %q", result.Data[0]["foo"])
		}
	case <-time.After(time.Second):
		t.Error("not resolved")
	}
}

func TestExecCommandWithResponse_Success(t *testing.T) {
	c := newTestClient(t)

	go func() {
		time.Sleep(20 * time.Millisecond)
		// The command sent by ExecCommandWithResponse contains "return_code=N".
		// Simulate server data row then ok error line with matching return_code.
		c.handleCommandLines("rowdata somekey=someval\nerror id=0 msg=ok return_code=1")
	}()

	data, err := c.ExecCommandWithResponse("dummycmd", 2*time.Second)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(data) != 1 || data[0]["somekey"] != "someval" {
		t.Errorf("unexpected data: %v", data)
	}
}

func TestExecCommandWithResponse_Timeout(t *testing.T) {
	c := newTestClient(t)

	start := time.Now()
	_, err := c.ExecCommandWithResponse("dummycmd", 50*time.Millisecond)
	elapsed := time.Since(start)

	if err == nil {
		t.Error("expected timeout error")
	}
	if !strings.Contains(err.Error(), "timeout") {
		t.Errorf("expected 'timeout' in error, got %v", err)
	}
	if elapsed < 40*time.Millisecond || elapsed > 500*time.Millisecond {
		t.Errorf("unexpected elapsed time: %v", elapsed)
	}
}

func TestExecCommandWithResponse_ServerError(t *testing.T) {
	c := newTestClient(t)

	go func() {
		time.Sleep(20 * time.Millisecond)
		c.handleCommandLines("error id=512 msg=invalid_size return_code=1")
	}()

	_, err := c.ExecCommandWithResponse("dummycmd", 2*time.Second)
	if err == nil {
		t.Error("expected error from server")
	}
	if !strings.Contains(err.Error(), "invalid_size") {
		t.Errorf("unexpected error message: %v", err)
	}
}

func mustUint32Str(rc uint32) string {
	return commands.ParseCommand("x return_code=" + itoa(rc)).Params["return_code"]
}

func itoa(n uint32) string {
	if n == 0 {
		return "0"
	}
	buf := make([]byte, 0, 10)
	for n > 0 {
		buf = append([]byte{byte('0' + n%10)}, buf...)
		n /= 10
	}

	return string(buf)
}

func TestSendTextMessageReportsServerRejection(t *testing.T) {
	c := newTestClient(t)
	go func() {
		time.Sleep(20 * time.Millisecond)
		c.handleCommandLines("error id=524 msg=client_is_flooding return_code=1")
	}()
	if e := c.SendTextMessage(1, 7, "hello"); e == nil || !strings.Contains(e.Error(), "524") {
		t.Fatalf("server rejection hidden: %v", e)
	}
}

func TestTextReturnCodeIsNotAParameter(t *testing.T) {
	c := newTestClient(t)
	c.UseCommandMiddleware(func(_ func(string) error) func(string) error {
		return func(raw string) error {
			p := commands.ParseCommand(raw)
			if p.Params["return_code"] != "1" || p.Params["msg"] != "return_code=999" {
				t.Errorf("bad command correlation: %s", raw)
			}
			c.handleCommandLines("error id=0 msg=ok return_code=1")
			return nil
		}
	})
	if e := c.SendTextMessage(1, 7, "return_code=999"); e != nil {
		t.Fatal(e)
	}
}

func TestConnectionRefusalPreservesServerCode(t *testing.T) {
	c := newTestClient(t)
	c.status = StatusConnecting
	lost := make(chan error, 1)
	c.OnDisconnected(func(e error) { lost <- e })
	c.handleCommand("error id=520 msg=invalid\\sloginname\\sor\\spassword")
	c.handleConnectionClosed(nil)
	select {
	case e := <-lost:
		var server *ServerError
		if !errors.As(e, &server) || server.ID != 520 {
			t.Fatal("connection refusal lost its code", e)
		}
	case <-time.After(time.Second):
		t.Fatal("connection refusal was not reported")
	}
}

func TestCommandTimeoutDoesNotExposeParameters(t *testing.T) {
	c := newTestClient(t)
	c.finalCmdHandler = func(string) error { return nil }
	_, e := c.ExecCommandWithResponse("clientmove clid=1 cid=2 cpw=private-password", time.Millisecond)
	if !errors.Is(e, ErrCommandTimeout) || strings.Contains(e.Error(), "private-password") || strings.Contains(e.Error(), "cpw=") {
		t.Fatal(e)
	}
}

func TestServerRemovalNotificationPreservesReason(t *testing.T) {
	for _, reason := range []int{4, 5, 6} {
		c := newTestClient(t)
		c.status = StatusConnected
		c.clid = 7
		lost := make(chan error, 1)
		c.OnDisconnected(func(e error) { lost <- e })
		command := fmt.Sprintf("notifyclientleftview clid=7 reasonid=%d reasonmsg=removed", reason)
		if reason == 4 {
			command = "notifyclientmoved clid=7 ctid=2 reasonid=4 reasonmsg=removed"
		}
		c.handleCommand(command)
		c.handleConnectionClosed(nil)
		select {
		case e := <-lost:
			var removed *RemovedError
			if !errors.As(e, &removed) || removed.Reason != reason {
				t.Fatal(reason, e)
			}
		case <-time.After(time.Second):
			t.Fatal("removal not delivered", reason)
		}
	}
}
