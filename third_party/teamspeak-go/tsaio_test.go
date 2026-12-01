package teamspeak

import (
	"testing"
	"time"
)

func TestTSResultRowsPreserveFirstField(t *testing.T) {
	c := newTestClient(t)
	rc, ch := c.cmdTrack.register()
	c.handleCommandLines("channellist cid=999 channel_name=Unsolicited|cid=998 channel_name=Other")
	c.handleCommandLines("channellistfinished")
	c.handleCommandLines("cid=1 client_nickname=First|cid=2 client_nickname=Second")
	c.handleCommand("error id=0 msg=ok return_code=" + mustUint32Str(rc))
	select {
	case result := <-ch:
		if len(result.Data) != 2 || result.Data[0]["cid"] != "1" || result.Data[1]["cid"] != "2" {
			t.Fatalf("wrong reply ownership or dropped first field: %+v", result.Data)
		}
	case <-time.After(time.Second):
		t.Fatal("reply was not resolved")
	}
}
