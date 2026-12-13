package tunnel

import "sync"

const metricsBundleSampleLimit = 1024

// RuntimeMetrics is a bounded in-memory surface for operational verification.
type RuntimeMetrics struct {
	mu sync.RWMutex

	mcpMessagesReceived  uint64
	mcpMessagesWritten   uint64
	mcpMessagesRead      uint64
	mcpMessagesSent      uint64
	websocketBundlesRecv uint64
	websocketBundlesSent uint64
	activeLocalBridges   int
	outboundQueueDepth   int
	messagesPerBundle    []int
}

// MetricsSnapshot is a consistent, bounded copy of RuntimeMetrics.
type MetricsSnapshot struct {
	MCPMessagesReceived      uint64
	MCPMessagesWritten       uint64
	MCPMessagesRead          uint64
	MCPMessagesSent          uint64
	WebSocketBundlesReceived uint64
	WebSocketBundlesSent     uint64
	ActiveLocalBridges       int
	OutboundQueueDepth       int
	MessagesPerBundle        []int
}

func NewRuntimeMetrics() *RuntimeMetrics { return &RuntimeMetrics{} }

func (m *RuntimeMetrics) recordBundleReceived(messages int) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.websocketBundlesRecv++
	m.mcpMessagesReceived += uint64(messages)
	m.mu.Unlock()
}

func (m *RuntimeMetrics) recordMessageWritten() {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.mcpMessagesWritten++
	m.mu.Unlock()
}

func (m *RuntimeMetrics) recordMessageRead() {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.mcpMessagesRead++
	m.mu.Unlock()
}

func (m *RuntimeMetrics) recordBundleSent(messages int) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.websocketBundlesSent++
	m.mcpMessagesSent += uint64(messages)
	if len(m.messagesPerBundle) == metricsBundleSampleLimit {
		copy(m.messagesPerBundle, m.messagesPerBundle[1:])
		m.messagesPerBundle = m.messagesPerBundle[:metricsBundleSampleLimit-1]
	}
	m.messagesPerBundle = append(m.messagesPerBundle, messages)
	m.mu.Unlock()
}

func (m *RuntimeMetrics) setActiveLocalBridges(value int) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.activeLocalBridges = value
	m.mu.Unlock()
}

func (m *RuntimeMetrics) setOutboundQueueDepth(value int) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.outboundQueueDepth = value
	m.mu.Unlock()
}

// Snapshot returns a bounded copy safe for inspection outside the runtime.
func (m *RuntimeMetrics) Snapshot() MetricsSnapshot {
	if m == nil {
		return MetricsSnapshot{}
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	return MetricsSnapshot{
		MCPMessagesReceived:      m.mcpMessagesReceived,
		MCPMessagesWritten:       m.mcpMessagesWritten,
		MCPMessagesRead:          m.mcpMessagesRead,
		MCPMessagesSent:          m.mcpMessagesSent,
		WebSocketBundlesReceived: m.websocketBundlesRecv,
		WebSocketBundlesSent:     m.websocketBundlesSent,
		ActiveLocalBridges:       m.activeLocalBridges,
		OutboundQueueDepth:       m.outboundQueueDepth,
		MessagesPerBundle:        append([]int(nil), m.messagesPerBundle...),
	}
}
