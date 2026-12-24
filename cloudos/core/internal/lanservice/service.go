package lanservice

import (
	"clouddesktop/cloudos/core/internal/distchunk"
	"clouddesktop/cloudos/core/internal/distnet"
	"clouddesktop/cloudos/core/internal/factorynative"
	"clouddesktop/cloudos/core/internal/imagebundle"
	"clouddesktop/cloudos/core/internal/imagerelease"
	"clouddesktop/cloudos/core/internal/lancontrol"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/netip"
	"sort"
	"sync"
	"sync/atomic"
	"time"
)

type Service struct {
	config   Config
	commands sync.Mutex
	mu       sync.Mutex
	current  *mode
}
type member struct {
	endpoint distnet.Peer
	lastSeen time.Time
	state    brief
	view     lancontrol.Peer
}
type mode struct {
	mu                    sync.Mutex
	ctx                   context.Context
	stop                  context.CancelFunc
	node                  *distnet.Node
	prefix                netip.Prefix
	local                 brief
	history               *imagerelease.History
	baseBytes, childBytes int64
	freeBytes             uint64
	view                  lancontrol.Snapshot
	peers                 map[string]*member
	task                  *job
	wg                    sync.WaitGroup
	backend               Backend
	cache                 string
	closed                bool
}
type job struct {
	forwarded atomic.Int64
	retries   atomic.Int64
	started   time.Time
	token     string
	ctx       context.Context
	stop      context.CancelFunc
	session   distnet.Session
	document  delivery
	signed    distnet.SignedManifest
	origin    distnet.Peer
	selected  map[string]bool
	read      distchunk.FetchFunc
	serving   sync.RWMutex
	done      chan struct{}
	progress  chan struct{}
}

func New(config Config) *Service {
	if config.Interfaces == nil {
		config.Interfaces = lancontrol.Interfaces
	}
	if config.Prefix == nil {
		config.Prefix = interfacePrefix
	}
	if config.Port == 0 {
		config.Port = distnet.DefaultPort
	}
	return &Service{config: config}
}
func interfacePrefix(name string, ip netip.Addr) (netip.Prefix, error) {
	nic, e := net.InterfaceByName(name)
	if e != nil {
		return netip.Prefix{}, e
	}
	addrs, e := nic.Addrs()
	if e != nil {
		return netip.Prefix{}, e
	}
	for _, a := range addrs {
		p, e := netip.ParsePrefix(a.String())
		if e == nil && p.Addr().Unmap() == ip {
			return p.Masked(), nil
		}
	}
	return netip.Prefix{}, errors.New("网卡地址已改变")
}
func (s *Service) Close() {
	s.commands.Lock()
	defer s.commands.Unlock()
	_ = s.leave(context.Background())
}
func (s *Service) leave(ctx context.Context) error {
	s.mu.Lock()
	m := s.current
	s.mu.Unlock()
	if m == nil {
		return nil
	}
	m.mu.Lock()
	m.closed = true
	m.stop()
	m.mu.Unlock()
	_ = m.node.Close()
	done := make(chan struct{})
	go func() { m.wg.Wait(); close(done) }()
	select {
	case <-done:
		s.mu.Lock()
		s.current = nil
		s.mu.Unlock()
		return nil
	case <-ctx.Done():
		return errors.New("正在安全结束同传，请稍后重试退出")
	}
}
func (s *Service) off() (lancontrol.Snapshot, error) {
	nics, e := s.config.Interfaces()
	return lancontrol.Snapshot{Role: "off", Phase: "idle", Peers: []lancontrol.Peer{}, Offers: []lancontrol.Offer{}, Interfaces: nics}, e
}
func (s *Service) enter(ctx context.Context, r lancontrol.Request) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	nics, e := s.config.Interfaces()
	if e != nil {
		return e
	}
	var addr netip.Addr
	for _, nic := range nics {
		if nic.Name == r.Interface {
			addr, e = netip.ParseAddr(nic.IP)
			break
		}
	}
	if e != nil || !addr.Is4() {
		return errors.New("未找到已选择的 IPv4 网卡")
	}
	prefix, e := s.config.Prefix(r.Interface, addr)
	if e != nil || !prefix.Contains(addr) {
		return errors.New("无法验证所选局域网")
	}
	m := &mode{prefix: prefix, backend: s.config.Backend, cache: s.config.CacheDir, peers: map[string]*member{}, view: lancontrol.Snapshot{Role: r.Role, Phase: "inspecting", Interfaces: nics, LinuxInstance: r.LinuxInstance}}
	if r.WindowsFirstInstall {
		if r.Role != "receiver" || r.LinuxInstance != "" {
			return errors.New("Windows 首装仅支持独立接收端")
		}
		m.view.WindowsFirstInstall = true
		m.view.Message = "正在核验 Windows 首装策略和空白系统分区，可随时退出同传。"
	} else if r.LinuxInstance != "" {
		if s.config.LinuxBackend == nil || (r.LinuxInstance == "new" && r.Role != "receiver") {
			return errors.New("当前环境不支持此 Linux 同传目标")
		}
		m.backend = s.config.LinuxBackend(r.LinuxInstance)
		m.view.Message = "正在核验 Linux 映像与存储池，请稍候，可随时退出同传。"
	} else {
		m.view.Message = "正在核验 Windows 映像。映像信息变化时需完整读取 VHDX，期间可随时退出同传。"
	}
	if m.backend == nil {
		return errors.New("同传后端未配置")
	}
	m.ctx, m.stop = context.WithCancel(context.Background())
	handlers := m.handlers()
	if wrap := s.config.WrapHandlers; wrap != nil {
		handlers = wrap(handlers)
	}
	node, e := distnet.Start(distnet.Config{BindIP: addr, Port: s.config.Port, Interface: r.Interface, Name: s.config.Name, Advertise: r.Role == "receiver", Summary: func() []byte {
		m.mu.Lock()
		defer m.mu.Unlock()
		if m.view.Role != "receiver" || m.closed || m.local.System == "" {
			return nil
		}
		return pack(publicSummary{brief: m.local, Free: m.freeBytes})
	}, Handlers: handlers})
	if e != nil {
		m.stop()
		return e
	}
	m.node = node
	m.view.Fingerprint = node.Peer().Pin
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		if err := m.inspectLocal(m.ctx); err != nil {
			m.mu.Lock()
			m.view.Phase, m.view.Message = "inspection-failed", err.Error()
			m.mu.Unlock()
		}
	}()
	s.mu.Lock()
	s.current = m
	s.mu.Unlock()
	return nil
}

func checkFirstInstallTarget(state factorynative.DistributionState) error {
	if !state.Empty || state.V0Digest != "" || state.V1Digest != "" || state.Pending || state.Draft || !imagerelease.ValidSystemID(state.SystemID) {
		return errors.New("Windows 首装要求空白目标；不会覆盖已安装的系统")
	}
	return nil
}

func (m *mode) inspectLocal(ctx context.Context) error {
	local, err := m.backend.Inspect(ctx)
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if local.SystemID == "" {
		return errors.New("本机映像缺少系统标识")
	}
	if m.view.WindowsFirstInstall {
		if err := checkFirstInstallTarget(local); err != nil {
			return err
		}
	}
	if m.view.Role == "sender" && local.Empty {
		return errors.New("空映像终端不能作发送端")
	}
	m.local, m.history = summarize(local), local.Release
	m.baseBytes, m.childBytes, m.freeBytes = local.V0Bytes, local.V1Bytes, local.FreeBytes
	m.view.Phase, m.view.Revision, m.view.Message = "ready", m.local.Revision, ""
	if m.view.Role == "sender" && m.local.Child != "" && m.local.Head == "" {
		m.view.Message = "旧版 V1 未登记发布身份。请在参考机上确认登记为 r1。"
	} else if m.node != nil && m.node.DiscoveryError() != nil {
		m.view.Message = "组播发现不可用；请在发送端手动添加本机 IPv4 地址"
	}
	return nil
}
func (m *mode) snapshot() lancontrol.Snapshot {
	ins := m.node.Invitations()
	m.mu.Lock()
	defer m.mu.Unlock()
	sat := m.view
	sat.Peers = []lancontrol.Peer{}
	sat.Offers = []lancontrol.Offer{}
	if m.view.Phase == "inspecting" || m.view.Phase == "inspection-failed" {
		return sat
	}
	for _, p := range m.peers {
		sat.Peers = append(sat.Peers, p.view)
	}
	sort.Slice(sat.Peers, func(i, j int) bool { return sat.Peers[i].ID < sat.Peers[j].ID })
	for _, in := range ins {
		if in.State != distnet.Pending {
			continue
		}
		var pv previewInfo
		if json.Unmarshal([]byte(in.Session.Preview), &pv) != nil || !pv.valid() {
			continue
		}
		action, behind, total := decision(m.local, pv, nil)
		sat.Offers = append(sat.Offers, lancontrol.Offer{ID: in.ID, IP: peerIP(in.Peer), Fingerprint: in.Peer.Pin, Sender: in.Peer.Name, Revision: pv.Target.Revision, Action: action, Behind: behind, Total: total})
	}
	return sat
}
func peerIP(p distnet.Peer) string {
	addr, e := netip.ParseAddrPort(p.Address)
	if e != nil {
		return ""
	}
	return addr.Addr().String()
}
func (s *Service) Command(ctx context.Context, r lancontrol.Request) (lancontrol.Snapshot, error) {
	var zero lancontrol.Snapshot
	if r.Verb != "status" && r.Verb != "interfaces" {
		s.commands.Lock()
		defer s.commands.Unlock()
	}
	s.mu.Lock()
	m := s.current
	s.mu.Unlock()
	if r.Verb == "leave" {
		if e := s.leave(ctx); e != nil {
			return zero, e
		}
		return s.off()
	}
	if r.Verb == "enter" {
		if m != nil {
			return zero, errors.New("请先退出当前同传模式")
		}
		if e := s.enter(ctx, r); e != nil {
			return zero, e
		}
		s.mu.Lock()
		m = s.current
		s.mu.Unlock()
	}
	if m == nil {
		if r.Verb == "status" || r.Verb == "interfaces" {
			return s.off()
		}
		return zero, errors.New("未进入同传模式")
	}
	var err error
	if r.Verb != "enter" && r.Verb != "status" && r.Verb != "interfaces" {
		m.mu.Lock()
		unavailable := m.closed || m.view.Phase == "inspecting" || m.view.Phase == "inspection-failed"
		m.mu.Unlock()
		if unavailable {
			return zero, errors.New("同传尚未就绪，请检查状态或退出后重试")
		}
	}
	switch r.Verb {
	case "enter", "status", "interfaces":
	case "discover", "lookup":
		err = m.discover(ctx, r, s.config.Port)
	case "reference", "send", "accept", "discard":
		m.mu.Lock()
		system := m.local.System
		m.mu.Unlock()
		if s.config.Authorize != nil {
			err = s.config.Authorize(system, r.Verb)
		}
		if err == nil {
			switch r.Verb {
			case "reference":
				err = m.reference()
			case "send":
				err = m.send(r)
			case "accept":
				err = m.accept(r.OfferID)
			case "discard":
				err = m.discard(ctx)
			}
		}
	case "reject":
		err = m.node.Respond(r.OfferID, false)
	case "cancel":
		m.mu.Lock()
		if m.task != nil {
			m.task.stop()
			m.view.Message = "已请求取消，等待磁盘操作安全退出"
		}
		m.mu.Unlock()
	default:
		err = errors.New("未知操作")
	}
	if err != nil {
		return zero, err
	}
	return m.snapshot(), nil
}
func (m *mode) discover(ctx context.Context, r lancontrol.Request, port int) error {
	m.mu.Lock()
	role, local, history := m.view.Role, m.local, m.history
	baseBytes, childBytes := m.baseBytes, m.childBytes
	m.mu.Unlock()
	if role != "sender" {
		return errors.New("只能在发送端发现终端")
	}
	var candidates []distnet.Peer
	if r.Verb == "lookup" {
		ip, e := netip.ParseAddr(r.IP)
		if e != nil || !m.prefix.Contains(ip) {
			return errors.New("只允许添加所选网卡同网段的单个接收端地址")
		}
		candidates = []distnet.Peer{{Address: netip.AddrPortFrom(ip, uint16(port)).String()}}
	} else {
		found, e := m.node.Discover(ctx)
		if e != nil {
			return e
		}
		candidates = found
	}
	if len(candidates) > 128 {
		return errors.New("设备过多，请在较小网段发现")
	}
	workers := make(chan struct{}, 8)
	var wg sync.WaitGroup
	var last error
	var lock sync.Mutex
	for _, c := range candidates {
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case workers <- struct{}{}:
				defer func() { <-workers }()
			case <-ctx.Done():
				return
			}
			addr, e := netip.ParseAddrPort(c.Address)
			if e != nil || !m.prefix.Contains(addr.Addr()) {
				return
			}
			p, data, e := m.node.Probe(ctx, c.Address)
			if e != nil {
				lock.Lock()
				last = e
				lock.Unlock()
				return
			}
			var b publicSummary
			if (c.Pin != "" && c.Pin != p.Pin) || p.Address != c.Address || p.Pin == m.node.Peer().Pin || json.Unmarshal(data, &b) != nil || b.System == "" {
				lock.Lock()
				last = errors.New("目标未作为有效接收端加入同传")
				lock.Unlock()
				return
			}
			action, behind, size := decision(b.brief, previewInfo{Target: local, BaseBytes: baseBytes, ChildBytes: childBytes}, history)
			m.mu.Lock()
			defer m.mu.Unlock()
			if old := m.peers[p.Pin]; old != nil && m.task != nil && m.task.selected[p.Pin] {
				select {
				case <-m.task.done:
				default:
					return
				}
			}
			if len(m.peers) >= 128 && m.peers[p.Pin] == nil {
				return
			}
			m.peers[p.Pin] = &member{endpoint: p, state: b.brief, view: lancontrol.Peer{ID: p.Pin, Fingerprint: p.Pin, Name: p.Name, IP: peerIP(p), Revision: b.Revision, Action: action, Behind: behind, Total: size, Free: b.Free, Phase: "ready"}}
		}()
	}
	wg.Wait()
	if r.Verb == "lookup" && last != nil {
		return last
	}
	return ctx.Err()
}
func (m *mode) launch(role, phase string, fn func(*job) error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed || m.view.Role != role {
		return errors.New("当前角色不能执行该操作")
	}
	if m.task != nil {
		select {
		case <-m.task.done:
			m.task.stop()
			for _, peer := range m.task.document.Roster {
				m.node.Revoke(peer, m.task.session)
			}
			if m.task.origin.Pin != "" {
				m.node.Revoke(m.task.origin, m.task.session)
			}
		default:
			return errors.New("已有同传任务运行中")
		}
	}
	ctx, stop := context.WithCancel(m.ctx)
	j := &job{ctx: ctx, stop: stop, started: time.Now(), done: make(chan struct{}), progress: make(chan struct{}, 1), selected: map[string]bool{}}
	m.task = j
	m.view.Phase = phase
	m.view.Message = ""
	m.view.Completed = 0
	m.view.Total = 0
	m.view.Rate, m.view.Retries, m.view.Forwarded = 0, 0, 0
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		defer close(j.done)
		e := fn(j)
		m.mu.Lock()
		defer m.mu.Unlock()
		if e != nil {
			if errors.Is(e, context.Canceled) {
				m.view.Phase = "cancelled"
				m.view.Message = "任务已取消；可用断点保留"
			} else {
				m.view.Phase = "failed"
				m.view.Message = e.Error()
			}
		} else {
			m.view.Phase = "done"
		}
	}()
	return nil
}
func (m *mode) reference() error {
	return m.launch("sender", "registering", func(j *job) error {
		m.mu.Lock()
		cur := m.local
		m.mu.Unlock()
		if cur.Head != "" || cur.Child == "" {
			return errors.New("只有未登记发布身份的 V1 才能作为参考版")
		}
		if err := m.backend.Register(j.ctx, cur.System, nil); err != nil {
			return err
		}
		st, err := m.backend.Inspect(j.ctx)
		if err != nil {
			return err
		}
		m.mu.Lock()
		m.local = summarize(st)
		m.history = st.Release
		m.baseBytes, m.childBytes, m.freeBytes = st.V0Bytes, st.V1Bytes, st.FreeBytes
		m.view.Revision = m.local.Revision
		m.view.Message = "本机发布身份已登记"
		m.mu.Unlock()
		return nil
	})
}
func (m *mode) discard(ctx context.Context) error {
	m.mu.Lock()
	j := m.task
	if m.view.Role != "receiver" || j == nil || j.token == "" || (m.view.Phase != "failed" && m.view.Phase != "cancelled") {
		m.mu.Unlock()
		return errors.New("没有可清理的已停止接收任务")
	}
	select {
	case <-j.done:
	default:
		m.mu.Unlock()
		return errors.New("接收任务仍在退出")
	}
	manifest, token := j.document.Image, j.token
	m.mu.Unlock()
	cleaner, ok := m.backend.(interface {
		Discard(context.Context, imagebundle.Manifest, string) error
	})
	if !ok {
		return errors.New("本机安装器不支持清理接收暂存")
	}
	if err := cleaner.Discard(ctx, manifest, token); err != nil {
		return err
	}
	m.mu.Lock()
	j.token = ""
	m.view.Phase = "ready"
	m.view.Message = "已清理该任务暂存，现有系统映像未变更"
	m.view.Completed, m.view.Total = 0, 0
	m.mu.Unlock()
	return nil
}

func signal(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}
func wait(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
