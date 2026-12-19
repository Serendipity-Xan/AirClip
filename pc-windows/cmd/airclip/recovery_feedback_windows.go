package main

import (
	"errors"

	"airclip/pc-windows/internal/sender"
)

// Keep the reason inspectable without putting raw network errors, file paths or
// identity material in the notification or the desktop snapshot.
type recoveryIssue string

func (e recoveryIssue) Error() string { return string(e) }
func (e recoveryIssue) Unwrap() error { return errNotAvailable }

const (
	errRecoveryIdentity   recoveryIssue = "原设备的证书不匹配。请核实设备身份，本次未继续"
	errRecoveryCapability recoveryIssue = "对方未提供原任务需要的恢复能力。请检查版本后再试"
	errRecoveryProof      recoveryIssue = "无法核实上一项的收件结果。请在接收设备查看记录，不要整批重发"
)

var errRecoveryPartial = errors.New("已找到局域网断点，点「继续传输」只补缺块和未发项")
var errRecoverySource = errors.New("源文件已改变或无法读取。请核对原文件与访问权限，已送达项不受影响")

func recoveryFeedback(d delivery, resume bool, err error) string {
	var issue recoveryIssue
	switch {
	case errors.Is(err, errLedger):
		return errLedger.Error()
	case errors.Is(err, sender.ErrLANCancelUnconfirmed):
		return "无法确认对方是否已保存取消记录。请在接收设备检查存储空间，再核对结果"
	case d.BatchCancelled:
		if d.has(pendingItem) {
			return errStoppedPending.Error()
		}
		return errStoppedBatch.Error()
	case errors.As(err, &issue):
		return issue.Error()
	case errors.Is(err, errNotAvailable):
		return "暂时无法核对原设备。请在两端打开 AirClip，确认已连接同一局域网后再试"
	case errors.Is(err, errRecoverySource):
		return errRecoverySource.Error()
	case errors.Is(err, sender.ErrLANHandoffMissing):
		return sender.ErrLANHandoffMissing.Error()
	case errors.Is(err, errSendChanged), errors.Is(err, sender.ErrNoAllowedRoute):
		return "设备身份或通道权限发生变化。请检查配对和局域网设置"
	case errors.Is(err, errRecoveryPartial):
		return errRecoveryPartial.Error()
	case errors.Is(err, errInterrupted) && d.has(pendingItem):
		if d.hasPartial() {
			return errRecoveryPartial.Error()
		}
		return "仍有待确认项，暂未找到可用断点。请先在接收设备查看文件，勿整批重发"
	case err != nil:
		return "传输未完成。请检查原设备与局域网连接，核对逐项结果后再操作"
	case !d.has(unsentItem) && !d.has(pendingItem) && !d.has(stoppedItem):
		return "本批已全部确认送达"
	case resume:
		return "已处理可继续的文件，请查看逐项结果"
	default:
		return "已核对收件结果，未重发任何文件"
	}
}

// Publish the outcome and release the action lease in the same critical
// section. An invalidated batch cannot leave an orphaned result notification.
func (s *deliveryShelf) completeAction(id string, resume bool, err error) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	defer delete(s.busy, id)
	d, ok := s.index[id]
	if !ok || s.closing || !s.busy[id] {
		return ""
	}
	if err != nil && !errors.Is(err, errRecoveryPartial) && !errors.Is(err, errInterrupted) {
		// Partial hints are ephemeral. A failed check must not keep an old
		// 'continue' button or the stale byte count on screen.
		d.Items = append([]deliveryFile(nil), d.Items...)
		for i := range d.Items {
			d.Items[i].Partial = nil
		}
	}
	d.Feedback = recoveryFeedback(d, resume, err)
	s.index[id] = d
	return d.Feedback
}
