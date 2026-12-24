package lanservice

import (
	"clouddesktop/cloudos/core/internal/distchunk"
	"clouddesktop/cloudos/core/internal/distnet"
	"clouddesktop/cloudos/core/internal/factorynative"
	"clouddesktop/cloudos/core/internal/imagebundle"
	"clouddesktop/cloudos/core/internal/lancontrol"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"
)

type report struct {
	Rate      int64  `json:"bytesPerSecond,omitempty"`
	Forwarded int64  `json:"forwardedBytes,omitempty"`
	Resumed   int64  `json:"resumedBytes,omitempty"`
	Retries   int64  `json:"retryCount,omitempty"`
	Phase     string `json:"phase"`
	Done      int64  `json:"done"`
	Total     int64  `json:"total"`
	Message   string `json:"message,omitempty"`
}

func (m *mode) handlers() distnet.Handlers {
	return distnet.Handlers{
		Manifest: func(ctx context.Context, p distnet.Peer, s distnet.Session) (distnet.SignedManifest, error) {
			m.mu.Lock()
			defer m.mu.Unlock()
			if m.task == nil || m.task.session != s || !m.task.selected[p.Pin] || m.task.ctx.Err() != nil {
				return distnet.SignedManifest{}, distnet.ErrUnauthorized
			}
			return m.task.signed, nil
		},
		Block: func(ctx context.Context, p distnet.Peer, s distnet.Session, digest string) ([]byte, error) {
			m.mu.Lock()
			j := m.task
			ok := j != nil && j.session == s && j.selected[p.Pin] && j.ctx.Err() == nil
			m.mu.Unlock()
			if !ok {
				return nil, distnet.ErrUnauthorized
			}
			hash, e := distchunk.ParseHash(digest)
			if e != nil {
				return nil, e
			}
			j.serving.RLock()
			defer j.serving.RUnlock()
			if j.read == nil {
				return nil, distnet.ErrNotFound
			}
			rd, e := j.read(ctx, hash)
			if errors.Is(e, distchunk.ErrChunkUnavailable) {
				return nil, distnet.ErrNotFound
			}
			if e != nil {
				return nil, e
			}
			defer rd.Close()
			data, err := io.ReadAll(io.LimitReader(rd, distchunk.MaxChunkSize+1))
			if err == nil {
				j.forwarded.Add(int64(len(data)))
			}
			return data, err
		},
		Progress: func(ctx context.Context, p distnet.Peer, s distnet.Session, raw []byte) error {
			var event report
			if json.Unmarshal(raw, &event) != nil || event.Done < 0 || event.Done > event.Total || event.Total > imagebundle.MaxRawSize || len(event.Message) > 1024 || event.Rate < 0 || event.Rate > imagebundle.MaxRawSize || event.Retries < 0 || event.Retries > 1<<32 || event.Forwarded < 0 || event.Forwarded > 128*imagebundle.MaxRawSize {
				return distnet.ErrIntegrity
			}
			if event.Resumed < 0 || event.Resumed > imagebundle.MaxRawSize || (event.Resumed != 0 && (event.Phase == "indexing" || event.Phase == "heartbeat")) {
				return distnet.ErrIntegrity
			}
			switch event.Phase {
			case "receiving", "verifying", "installing", "failed", "cancelled", "indexing", "heartbeat":
			default:
				return distnet.ErrIntegrity
			}
			m.mu.Lock()
			defer m.mu.Unlock()
			j := m.task
			if j == nil || j.session != s || !j.selected[p.Pin] || m.view.Role != "sender" {
				return distnet.ErrUnauthorized
			}
			dest := m.peers[p.Pin]
			if event.Resumed > 0 {
				var stageBytes int64
				if dest.view.Action == "full" {
					stageBytes = j.document.Image.V0.Size
				}
				if child := j.document.Image.V1; child != nil && (dest.view.Action == "full" || dest.view.Action == "v1-only" || dest.view.Action == "delta") {
					stageBytes += child.Size
				}
				if event.Resumed > stageBytes || event.Done > stageBytes-event.Resumed {
					return distnet.ErrIntegrity
				}
			}
			if dest.view.Phase == "done" {
				return nil
			}
			if dest.view.Phase == "failed" || dest.view.Phase == "cancelled" || j.ctx.Err() != nil {
				return distnet.ErrUnauthorized
			}
			dest.lastSeen = time.Now()
			if event.Phase == "heartbeat" {
				return nil
			}
			dest.view.Phase, dest.view.Message = event.Phase, event.Message
			if event.Phase != "indexing" {
				dest.view.Completed, dest.view.Total = event.Done, event.Total
				dest.view.Resumed = event.Resumed
				dest.view.Rate, dest.view.Forwarded, dest.view.Retries = event.Rate, event.Forwarded, event.Retries
				m.view.Phase = "sending"
			}
			m.totals(j)
			signal(j.progress)
			return nil
		},
		Receipt: func(ctx context.Context, p distnet.Peer, s distnet.Session, raw []byte) error {
			var receipt factorynative.DistributionReceipt
			if err := json.Unmarshal(raw, &receipt); err != nil {
				return err
			}
			m.mu.Lock()
			defer m.mu.Unlock()
			j := m.task
			if j == nil || j.session != s || !j.selected[p.Pin] || m.view.Role != "sender" {
				return distnet.ErrUnauthorized
			}
			b := imageSummary(j.document.Image)
			if !receipt.Bootable || receipt.SystemID != b.System || receipt.V0Digest != b.Base || receipt.V1Digest != b.Child || receipt.ReleaseID != b.Head || receipt.Revision != b.Revision || receipt.ManifestHash != distchunk.Sum(pack([]any{"cloudos/distribution-manifest/v1", j.document.Image})).String() {
				return distnet.ErrIntegrity
			}
			dest := m.peers[p.Pin]
			if dest.view.Phase != "done" && (j.ctx.Err() != nil || dest.view.Phase == "failed" || dest.view.Phase == "cancelled") {
				return distnet.ErrUnauthorized
			}
			dest.view.Phase = "done"
			dest.view.Rate = 0
			dest.view.Completed = dest.view.Total
			dest.view.Revision = b.Revision
			dest.view.Message = "本机启动登记已提交"
			dest.state = b
			m.totals(j)
			signal(j.progress)
			return nil
		},
	}
}

func (m *mode) peerDeadlines(j *job, now time.Time, idle time.Duration) (finished int, failed int, wake time.Duration) {
	wake = idle
	for id := range j.selected {
		peer := m.peers[id]
		switch peer.view.Phase {
		case "done":
			finished++
		case "failed", "cancelled":
			finished++
			failed++
		default:
			remaining := peer.lastSeen.Add(idle).Sub(now)
			if remaining > 0 {
				wake = min(wake, remaining)
				continue
			}
			peer.view.Phase = "failed"
			peer.view.Rate = 0
			peer.view.Message = "接收端长时间未响应，未收到安装回执；请重新配对续传"
			finished++
			failed++
		}
	}
	return
}

func (m *mode) totals(j *job) {
	var done, total, rate, forwarded, retries int64
	for id := range j.selected {
		if p := m.peers[id]; p != nil {
			done += p.view.Completed
			total += p.view.Total
			rate += p.view.Rate
			forwarded += p.view.Forwarded
			retries += p.view.Retries
		}
	}
	m.view.Completed, m.view.Total = done, total
	m.view.Rate, m.view.Forwarded, m.view.Retries = rate, forwarded, retries
}

func indexMiB(size int64) string {
	return strings.TrimRight(strings.TrimRight(strconv.FormatFloat(float64(size)/(1<<20), 'f', 3, 64), "0"), ".")
}

func (m *mode) senderIndexProgress(j *job) func(indexProgress) {
	var previous indexProgress
	var reported time.Time
	return func(progress indexProgress) {
		now := time.Now()
		firstRead := previous.read == 0 && progress.read > 0
		complete := progress.read+progress.reused == progress.total
		if !firstRead && !complete && progress.reused == previous.reused && now.Sub(reported) < 250*time.Millisecond {
			return
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		if m.task != j || j.ctx.Err() != nil || (m.view.Phase != "preparing" && m.view.Phase != "indexing") {
			return
		}
		previous, reported = progress, now
		m.view.Phase = "indexing"
		m.view.Message = fmt.Sprintf("创建本地索引：已读取 %s MiB / %s MiB", indexMiB(progress.read), indexMiB(progress.total))
		if progress.reused > 0 {
			m.view.Message += fmt.Sprintf("；已复用 %s MiB 的已验证索引", indexMiB(progress.reused))
		}
	}
}

func (m *mode) launchTransfer(role, phase string, fn func(*job) error) error {
	reset := make(chan struct{})
	if err := m.launch(role, phase, func(j *job) error {
		m.mu.Lock()
		m.view.Resumed = 0
		for _, peer := range m.peers {
			peer.view.Resumed = 0
		}
		m.mu.Unlock()
		close(reset)
		return fn(j)
	}); err != nil {
		return err
	}
	<-reset
	return nil
}

func (m *mode) send(r lancontrol.Request) error {
	if len(r.Peers) == 0 || len(r.Peers) > 128 {
		return errors.New("请选择 1 至 128 台接收端")
	}
	m.mu.Lock()
	var roster []distnet.Peer
	for _, id := range r.Peers {
		p := m.peers[id]
		if p == nil || !allowed(p.view.Action) {
			m.mu.Unlock()
			return errors.New("所选接收端不在可执行清单中，请重新发现")
		}
		roster = append(roster, p.endpoint)
	}
	m.mu.Unlock()
	return m.launchTransfer("sender", "preparing", func(j *job) error {
		defer j.stop()
		m.mu.Lock()
		if err := j.ctx.Err(); err != nil {
			m.mu.Unlock()
			return err
		}
		m.view.Message = "正在打开并校验已封存映像，尚未开始读取索引数据"
		m.mu.Unlock()
		return m.backend.Export(j.ctx, func(manifest imagebundle.Manifest, src imagebundle.ExportRequest) error {
			chunks, origin, err := indexedProgress(j.ctx, m.cache, src, nil, m.senderIndexProgress(j))
			if err != nil {
				return err
			}
			m.mu.Lock()
			if err := j.ctx.Err(); err != nil {
				m.mu.Unlock()
				return err
			}
			m.view.Message = "本地索引已就绪，正在校验并签署发送清单"
			m.mu.Unlock()
			doc := delivery{Version: 1, Image: manifest, Chunks: chunks, Topology: r.Topology, Roster: roster}
			if err := doc.validate(roster[0], m.prefix); err != nil {
				return err
			}
			data := pack(doc)
			signed, err := m.node.SignManifest(data)
			if err != nil {
				return err
			}
			var nonce [16]byte
			if _, err := rand.Read(nonce[:]); err != nil {
				return err
			}
			pv := previewInfo{Target: imageSummary(manifest), BaseBytes: manifest.V0.Size, Topology: r.Topology}
			if manifest.V1 != nil {
				pv.ChildBytes = manifest.V1.Size
			}
			session := distnet.Session{ID: hex.EncodeToString(nonce[:]), ManifestSHA256: distchunk.Sum(data).String(), Preview: string(pack(pv))}
			j.serving.Lock()
			j.read = origin.ReadChunk
			j.serving.Unlock()
			defer func() { j.serving.Lock(); j.read = nil; j.serving.Unlock() }()
			m.mu.Lock()
			if err := j.ctx.Err(); err != nil {
				m.mu.Unlock()
				return err
			}
			j.session, j.signed, j.document = session, signed, doc
			m.view.Phase = "pairing"
			m.view.Message = ""
			for _, dest := range roster {
				p := m.peers[dest.Pin]
				action, diff, size := decision(p.state, pv, manifest.Release)
				p.view.Phase = "waiting"
				p.lastSeen = time.Now()
				p.view.Message = ""
				p.view.Rate, p.view.Retries, p.view.Forwarded = 0, 0, 0
				p.view.Completed = 0
				p.view.Action, p.view.Behind, p.view.Total = action, diff, size
				j.selected[dest.Pin] = true
				if !allowed(action) {
					p.view.Phase = "failed"
					p.view.Message = "目标版本不兼容"
				}
			}
			m.totals(j)
			m.mu.Unlock()
			pairCtx, stopPairing := context.WithCancel(j.ctx)
			defer stopPairing()
			for _, dest := range roster {
				dest := dest
				m.mu.Lock()
				executable := allowed(m.peers[dest.Pin].view.Action)
				m.mu.Unlock()
				if !executable {
					continue
				}
				m.wg.Add(1)
				go func() {
					defer m.wg.Done()
					var in distnet.Invitation
					var e error
					for attempt := 0; attempt < 3; attempt++ {
						in, e = m.node.Invite(pairCtx, dest, session)
						if e == nil || wait(pairCtx, 250*time.Millisecond) != nil {
							break
						}
					}
					if e == nil {
						until := time.Now().Add(10 * time.Minute)
						for time.Now().Before(until) {
							var state distnet.PairingState
							state, e = m.node.PairingStatus(pairCtx, in)
							if e == nil && state == distnet.Accepted {
								m.publishRoster(j)
								return
							}
							if state == distnet.Rejected {
								e = errors.New("接收端已拒绝")
								break
							}
							if wait(pairCtx, 300*time.Millisecond) != nil {
								return
							}
						}
						if e == nil {
							e = errors.New("等待接收端确认超时")
						}
					}
					m.mu.Lock()
					if m.task == j {
						p := m.peers[dest.Pin]
						if p.view.Phase != "done" {
							p.view.Phase = "failed"
							p.view.Message = e.Error()
						}
					}
					m.mu.Unlock()
					signal(j.progress)
				}()
			}
			const idle = 12 * time.Minute
			timer := time.NewTimer(idle)
			defer timer.Stop()
			for {
				m.mu.Lock()
				finished, failed, wake := m.peerDeadlines(j, time.Now(), idle)
				m.totals(j)
				m.mu.Unlock()
				if finished == len(roster) {
					if failed > 0 {
						return fmt.Errorf("%d 台未完成，可重新选择续传；已完成终端不需重装", failed)
					}
					return nil
				}
				timer.Reset(wake)
				select {
				case <-j.ctx.Done():
					return j.ctx.Err()
				case <-j.progress:
				case <-timer.C:
				}
			}
		})
	})
}
