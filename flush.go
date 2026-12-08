package dlqdump

import "sync/atomic"

type flushReason uint8

const (
	flushReasonSize flushReason = iota
	flushReasonInterval
	flushReasonForce
)

// Flush data collected in the queue.
func (q *Queue) flush(reason flushReason) error {
	q.mux.Lock()
	defer q.mux.Unlock()
	if reason == flushReasonForce {
		q.timer.stop()
		atomic.StoreUint32(&q.timerOn, 0)
	}
	return q.flushLF(reason)
}

// Lock-free version of flush method.
func (q *Queue) flushLF(reason flushReason) (err error) {
	size := q.config.Writer.Size()
	if size == 0 {
		q.logf("flush skip: reason=%s", reason)
	} else if err = q.config.Writer.Flush(); err != nil {
		q.m().Fail("flush fail")
		q.logf("flush fail: reason=%s bytes=%d err=%v", reason, size, err)
		return
	} else {
		q.logf("flush success: reason=%s bytes=%d", reason, size)
	}

	q.config.MetricsWriter.Flush(reason.String(), int(size))

	return
}

func (r flushReason) String() string {
	switch r {
	case flushReasonSize:
		return "size limit"
	case flushReasonInterval:
		return "reach interval"
	case flushReasonForce:
		return "force"
	default:
		return "unknown"
	}
}
