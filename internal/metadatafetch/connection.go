package metadatafetch

import (
	"context"
	"net"
	"sync"
)

type connectionOwner struct {
	mu        sync.Mutex
	closed    bool
	conn      net.Conn
	dials     sync.WaitGroup
	closeOnce sync.Once
	cancel    context.CancelFunc
}

func (o *connectionOwner) connect(ctx context.Context, network, port string, ips []net.IP, dial dialer) (net.Conn, error) {
	o.mu.Lock()
	if o.closed {
		o.mu.Unlock()
		return nil, ErrConnect
	}
	o.dials.Add(1)
	o.mu.Unlock()
	defer o.dials.Done()
	conn, err := dialCandidates(ctx, network, port, ips, dial)
	if err != nil {
		return nil, err
	}
	o.mu.Lock()
	if o.closed || o.conn != nil {
		o.mu.Unlock()
		_ = conn.Close()
		return nil, ErrConnect
	}
	o.conn = conn
	o.mu.Unlock()
	return conn, nil
}

func (o *connectionOwner) close() {
	o.closeOnce.Do(func() {
		o.mu.Lock()
		o.closed = true
		conn := o.conn
		o.mu.Unlock()
		o.cancel()
		if conn != nil {
			_ = conn.Close()
		}
		o.dials.Wait()
	})
}
