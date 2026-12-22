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

func (es *batchJobEventSource) getBroadcaster() *jobEventBroadcaster {
	es.mu.RLock()
	broadcaster := es.eventBroadcaster
	es.mu.RUnlock()
	return broadcaster
}

func (es *batchJobEventSource) Subscribe() JobEventSubscriber {
	broadcaster := es.getBroadcaster()
	if broadcaster == nil {
		ch := make(chan JobEvent)
		close(ch)
		return &channelSubscriber{ch: ch, closed: true}
	}
	return broadcaster.Subscribe()
}

func (es *batchJobEventSource) SendJobEvent(event JobEvent) {
	if broadcaster := es.getBroadcaster(); broadcaster != nil {
		broadcaster.Send(event)
	}
}

func (es *batchJobEventSource) CloseEventBroadcaster() {
	if broadcaster := es.getBroadcaster(); broadcaster != nil {
		broadcaster.Close()
	}
}

func (es *batchJobEventSource) SetKeepOpen(keepOpen bool) {
	es.mu.Lock()
	es.keepBroadcasterOpen = keepOpen
	es.mu.Unlock()
}
