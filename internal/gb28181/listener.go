package gb28181

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/emiago/sipgo/sip"
)

// Each manager owns a single UDP socket. sipgo's general ServeUDP indexes
// every remote address until the listener exits. Route by live transaction
// instead, leaving the SIP state machines, timers and retransmits to sipgo.
type sipListener struct {
	manager *Manager
	conn    *sip.UDPConnection

	mu        sync.Mutex
	clients   map[string]*sip.ClientTx
	servers   map[string]*sip.ServerTx
	responses sync.WaitGroup
}

func newSIPListener(m *Manager, socket net.PacketConn) *sipListener {
	local := socket.LocalAddr().String()
	l := &sipListener{
		manager: m,
		conn:    &sip.UDPConnection{PacketConn: socket, PacketAddr: local, Listener: true},
		clients: make(map[string]*sip.ClientTx),
		servers: make(map[string]*sip.ServerTx),
	}
	m.ua.TransportLayer().Pool("udp").Add(local, l.conn)
	m.client.TxRequester = l
	return l
}

// Request is the sipgo client hook. Register the receive path before Init
// sends the datagram, including for the last REGISTER during shutdown.
func (l *sipListener) Request(ctx context.Context, req *sip.Request) (sip.ClientTransaction, error) {
	tx, err := l.manager.ua.TransactionLayer().NewClientTransaction(ctx, req)
	if err != nil {
		return nil, err
	}
	l.mu.Lock()
	l.clients[tx.Key()] = tx
	tx.OnTerminate(func(key string, _ error) {
		l.mu.Lock()
		if l.clients[key] == tx {
			delete(l.clients, key)
		}
		l.mu.Unlock()
	})
	l.mu.Unlock()
	if err := tx.Init(); err != nil {
		tx.Terminate()
		return nil, err
	}
	return tx, nil
}

func (l *sipListener) serve() error {
	// A full datagram buffer avoids truncation and WSAEMSGSIZE on Windows.
	buf := make([]byte, 65535)
	for {
		n, peer, err := l.conn.ReadFrom(buf)
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return nil
			}
			return fmt.Errorf("read SIP UDP: %w", err)
		}
		if n <= 4 || n > int(sip.TransportBufferReadSize) {
			continue
		}
		msg, err := sip.ParseMessage(buf[:n])
		if err != nil {
			continue
		}
		msg.SetSource(peer.String())
		msg.SetTransport("UDP")
		switch v := msg.(type) {
		case *sip.Response:
			l.receiveResponse(v)
		case *sip.Request:
			if l.manager.acceptRequest() {
				l.receiveRequest(v)
			}
		}
	}
}

func (l *sipListener) receiveResponse(res *sip.Response) {
	key, err := sip.ClientTxKeyMake(res)
	if err != nil {
		return
	}
	l.mu.Lock()
	tx := l.clients[key]
	l.mu.Unlock()
	if tx != nil {
		// Receive can block until the client consumes the result.
		l.responses.Go(func() { tx.Receive(res) })
	}
}

func (l *sipListener) receiveRequest(req *sip.Request) {
	m := l.manager
	if req.IsCancel() {
		// Validate the full pending INVITE identity before producing a 487.
		l.handleCancel(req)
		m.requestWG.Done()
		return
	}
	key, err := sip.ServerTxKeyMake(req)
	if req.IsAck() {
		// Confirm 2xx synchronously before reading a following BYE. A non-2xx
		// ACK still needs to reach the original transaction's state machine.
		m.receivedACKs.Add(1)
		if err != nil || m.confirmAck(req) {
			m.requestWG.Done()
			return
		}
	} else if err != nil {
		// No transaction will reach onInvite. Attribute a malformed INVITE
		// only if the normal source and registration checks identify a target.
		if req.IsInvite() && sipRequestAllowed(req) {
			if target := m.findTarget(req, ""); target != nil {
				target.invites.Add(1)
				m.playbacks.begin(target, time.Now()).end(400, "identity")
				target.rejectInvite("identity")
			}
		}
		l.respondStateless(req, sip.NewResponseFromRequest(req, 400, "Bad Request", nil))
		m.requestWG.Done()
		return
	}
	go func() {
		defer m.requestWG.Done()
		l.dispatch(key, req)
	}()
}

func (l *sipListener) dispatch(key string, req *sip.Request) {
	l.mu.Lock()
	if tx := l.servers[key]; tx != nil {
		l.mu.Unlock()
		if err := tx.Receive(req); err != nil {
			l.manager.log("SIP transaction rejected request", "error", err)
		}
		return
	}
	if req.IsAck() {
		l.mu.Unlock()
		return
	}
	conn := l.replyConnection(req)
	conn.Ref(1) // sipgo releases this reference when the transaction ends.
	tx := sip.NewServerTx(key, req, conn, sip.DefaultLogger())
	if err := tx.Init(); err != nil {
		l.mu.Unlock()
		conn.TryClose()
		l.manager.log("initialize SIP transaction failed", "error", err)
		return
	}
	l.servers[key] = tx
	tx.OnTerminate(l.removeServer)
	l.mu.Unlock()
	defer tx.TerminateGracefully()
	m := l.manager
	m.routes.RLock()
	defer m.routes.RUnlock()
	switch req.Method {
	case sip.INVITE:
		m.onInvite(req, tx)
	case sip.BYE:
		m.onBye(req, tx)
	case sip.MESSAGE:
		m.onMessage(req, tx)
	case sip.OPTIONS:
		m.onOptions(req, tx)
	default:
		m.onNoRoute(req, tx)
	}
}

func (l *sipListener) removeServer(key string, _ error) {
	l.mu.Lock()
	delete(l.servers, key)
	l.mu.Unlock()
}

// The receive loop, request handlers, and outbound workers have exited.
func (l *sipListener) closeTransactions() {
	l.responses.Wait()
	l.mu.Lock()
	servers := l.servers
	l.servers = nil
	// A finalized INVITE can keep sipgo's timer L for up to 32 seconds.
	// Its termination callback no longer needs the gateway or media graph.
	l.manager = nil
	l.mu.Unlock()
	for _, tx := range servers {
		tx.Terminate()
	}
}

type sipReplyRoute struct {
	destination string
	received    string
	rport       string
}

// RFC 3261 section 18.2.2 uses the packet's source IP and Via port. RFC 3581
// rport selects the actual source port. Never change the request's source:
// the gateway uses it separately for target selection and admission.
func replyRoute(req *sip.Request) sipReplyRoute {
	route := sipReplyRoute{destination: req.Source()}
	via := req.Via()
	if via == nil {
		return route
	}
	// sipgo supplies both received and rport for the common lowercase form.
	if value, ok := via.Params.Get("rport"); ok && value == "" {
		return route
	}
	host, sourcePort, _ := net.SplitHostPort(route.destination)
	if via.Host != host {
		route.received = host
	}
	port := via.Port
	if value, ok := headerParam(via.Params, "rport"); ok {
		if value == "" {
			route.received, route.rport = host, sourcePort
			return route
		}
		if p, err := strconv.ParseUint(value, 10, 16); err == nil {
			port = int(p)
		}
	}
	if port == 0 {
		port = sip.DefaultUdpPort
	}
	if targetPort := strconv.Itoa(port); targetPort != sourcePort {
		route.destination = net.JoinHostPort(host, targetPort)
	}
	return route
}

func (l *sipListener) replyConnection(req *sip.Request) sip.Connection {
	route := replyRoute(req)
	if route.received == "" && route.destination == req.Source() {
		return l.conn
	}
	return &viaReply{l.conn, route}
}

type viaReply struct {
	*sip.UDPConnection
	sipReplyRoute
}

func (c *viaReply) WriteMsg(msg sip.Message) error {
	response, ok := msg.(*sip.Response)
	if !ok {
		return errors.New("expected SIP response")
	}
	// The original is shared with retransmissions and the ACK timer.
	res := response.Clone()
	res.SetDestination(c.destination)
	if c.received != "" {
		via := res.Via()
		for i, param := range via.Params {
			if strings.EqualFold(param.K, "received") {
				via.Params[i].K = "received"
			}
			if c.rport != "" && strings.EqualFold(param.K, "rport") {
				via.Params[i].V = c.rport
			}
		}
		via.Params.Add("received", c.received)
	}
	return c.UDPConnection.WriteMsg(res)
}

func (l *sipListener) respondStateless(req *sip.Request, res *sip.Response) {
	if err := l.replyConnection(req).WriteMsg(res); err != nil {
		l.manager.log("send stateless SIP response failed", "status", res.StatusCode, "error", err)
	}
}

func (l *sipListener) handleCancel(req *sip.Request) {
	status, reason := 481, "Call/Transaction Does Not Exist"
	var tag string
	if req.CSeq() == nil || req.CSeq().MethodName != sip.CANCEL || req.Via() == nil {
		status, reason = 400, "Bad Request"
	} else if tag = l.manager.dialogs.cancel(req, l.manager.findTarget(req, ""), time.Now()); tag != "" {
		status, reason = 200, "OK"
	}
	response := sip.NewResponseFromRequest(req, status, reason, nil)
	if tag != "" {
		response.To().Params.Add("tag", tag)
	}
	l.respondStateless(req, response)
}
