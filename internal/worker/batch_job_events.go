package worker

import (
	"sync"
)

type batchJobEventSource struct {
	mu                  sync.RWMutex         `json:"-"`
	eventBroadcaster    *jobEventBroadcaster `json:"-"`
	keepBroadcasterOpen bool                 `json:"-"`
}

func newBatchJobEventSource() batchJobEventSource {
	return batchJobEventSource{
		eventBroadcaster: newJobEventBroadcaster(),
	}
}

func (es *batchJobEventSource) Subscribe() JobEventSubscriber {
	es.mu.RLock()
	broadcaster := es.eventBroadcaster
	es.mu.RUnlock()

	if broadcaster == nil {
		ch := make(chan JobEvent)
		close(ch)
		return &channelSubscriber{ch: ch, closed: true}
	}
	return broadcaster.Subscribe()
}

func (es *batchJobEventSource) SendJobEvent(event JobEvent) {
	es.mu.RLock()
	broadcaster := es.eventBroadcaster
	es.mu.RUnlock()

	if broadcaster != nil {
		broadcaster.Send(event)
	}
}

func (es *batchJobEventSource) CloseEventBroadcaster() {
	es.mu.RLock()
	broadcaster := es.eventBroadcaster
	es.mu.RUnlock()

	if broadcaster != nil {
		broadcaster.Close()
	}
}

func (es *batchJobEventSource) SetKeepOpen(keepOpen bool) {
	es.mu.Lock()
	es.keepBroadcasterOpen = keepOpen
	es.mu.Unlock()
}
