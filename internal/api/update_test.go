package api

import (
	"testing"

	"github.com/egoist/mygo"

	"github.com/gbandszxc/pyxidanthera/internal/contract"
)

// fakeUpdateProgressChannel 记录发送的进度载荷，并可模拟通道关闭。
type fakeUpdateProgressChannel struct {
	calls    int
	failAt   int
	payloads []contract.UpdateProgress
}

func (c *fakeUpdateProgressChannel) Send(progress contract.UpdateProgress) error {
	c.calls++
	c.payloads = append(c.payloads, progress)
	if c.failAt > 0 && c.calls >= c.failAt {
		return mygo.ErrChannelClosed
	}
	return nil
}

// 通道关闭（Send 返回 ErrChannelClosed）后不再发送，避免对已关闭通道反复写。
func TestUpdateProgressSenderStopsAfterChannelClosed(t *testing.T) {
	channel := &fakeUpdateProgressChannel{failAt: 2}
	send := updateProgressSender(channel)
	for i := range 4 {
		if err := send(contract.UpdateProgress{Downloaded: uint64(i)}); err != nil {
			t.Fatalf("第 %d 次发送返回错误: %v", i+1, err)
		}
	}
	if channel.calls != 2 {
		t.Fatalf("通道关闭后 Send 调用次数 = %d, want 2", channel.calls)
	}
	if len(channel.payloads) != 2 || channel.payloads[1].Downloaded != 1 {
		t.Fatalf("通道关闭前发送的载荷 = %+v", channel.payloads)
	}
}
