package lanservice

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"clouddesktop/cloudos/core/internal/distchunk"
	"clouddesktop/cloudos/core/internal/distnet"
	"clouddesktop/cloudos/core/internal/factorynative"
)

func (m *mode) accept(id string) error {
	for _, in := range m.node.Invitations() {
		if in.ID != id || in.State != distnet.Pending {
			continue
		}
		var offer previewInfo
		if json.Unmarshal([]byte(in.Session.Preview), &offer) != nil || !offer.valid() {
			return errors.New("邀请预览无效")
		}
		m.mu.Lock()
		local := m.local
		m.mu.Unlock()
		action, _, _ := decision(local, offer, nil)
		if !allowed(action) {
			return fmt.Errorf("不能接收此版本：%s", action)
		}
		return m.launchTransfer("receiver", "pairing", func(j *job) error {
			if err := m.node.Respond(in.ID, true); err != nil {
				return err
			}
			err := m.receive(j, in, offer)
			if err != nil {
				phase := "failed"
				if errors.Is(err, context.Canceled) {
					phase = "cancelled"
				}
				m.mu.Lock()
				done, total, resumed := m.view.Completed, m.view.Total, m.view.Resumed
				m.mu.Unlock()
				m.emit(in, report{Phase: phase, Done: done, Total: total, Resumed: resumed, Message: err.Error()}, m.ctx)
			}
			return err
		})
	}
	return errors.New("邀请已失效，请重新发起同传")
}

func (m *mode) emit(in distnet.Invitation, e report, ctx context.Context) {
	m.mu.Lock()
	if j := m.task; j != nil {
		e.Forwarded = j.forwarded.Load()
		e.Retries = j.retries.Load()
		if e.Phase == "receiving" {
			e.Rate = int64(float64(e.Done) / max(0.001, time.Since(j.started).Seconds()))
		}
		m.view.Forwarded, m.view.Retries, m.view.Rate = e.Forwarded, e.Retries, e.Rate
	}
	m.view.Phase, m.view.Completed, m.view.Total, m.view.Resumed = e.Phase, e.Done, e.Total, e.Resumed
	m.mu.Unlock()
	notify, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	_ = m.node.SendProgress(notify, in.Peer, in.Session, pack(e))
}

func (m *mode) receive(j *job, in distnet.Invitation, offer previewInfo) error {
	heartbeat, cancel := context.WithCancel(j.ctx)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-heartbeat.Done():
				return
			case <-ticker.C:
				notify, stop := context.WithTimeout(heartbeat, 2*time.Second)
				_ = m.node.SendProgress(notify, in.Peer, in.Session, pack(report{Phase: "heartbeat"}))
				stop()
			}
		}
	}()
	defer func() { cancel(); <-stopped }()
	var signed distnet.SignedManifest
	var err error
	for attempt := 0; attempt < 16; attempt++ {
		signed, err = m.node.FetchManifest(j.ctx, in.Peer, in.Session, in.Peer.Pin)
		if err == nil {
			break
		}
		if !errors.Is(err, distnet.ErrUnauthorized) {
			return err
		}
		if err = wait(j.ctx, 200*time.Millisecond); err != nil {
			return err
		}
		err = distnet.ErrUnauthorized
	}
	if err != nil {
		return err
	}
	var doc delivery
	if err = json.Unmarshal(signed.Bytes, &doc); err != nil {
		return err
	}
	if err = doc.validate(m.node.Peer(), m.prefix); err != nil {
		return err
	}
	childBytes := int64(0)
	if doc.Image.V1 != nil {
		childBytes = doc.Image.V1.Size
	}
	if offer.Target != imageSummary(doc.Image) || offer.BaseBytes != doc.Image.V0.Size || offer.ChildBytes != childBytes || offer.Topology != doc.Topology {
		return errors.New("已确认的邀请与已签名清单不匹配")
	}
	m.mu.Lock()
	j.session, j.document, j.signed, j.origin = in.Session, doc, signed, in.Peer
	for _, endpoint := range doc.Roster {
		if endpoint.Pin == in.Peer.Pin {
			m.mu.Unlock()
			return errors.New("发送端不能出现在接收名单")
		}
		j.selected[endpoint.Pin] = true
	}
	m.mu.Unlock()
	preview, err := m.backend.Preview(j.ctx, doc.Image)
	if err != nil {
		return err
	}
	if m.view.WindowsFirstInstall {
		if err := checkFirstInstallTarget(preview.State); err != nil {
			return err
		}
	}
	action, _, _ := decision(summarize(preview.State), offer, doc.Image.Release)
	if action == "adopt" {
		if err = m.backend.Register(j.ctx, doc.Image.SystemID, doc.Image.Release); err != nil {
			return err
		}
		preview, err = m.backend.Preview(j.ctx, doc.Image)
		if err != nil {
			return err
		}
	}
	if !allowed(action) || !preview.CanInstall {
		if preview.Reason != "" {
			return fmt.Errorf("本机拒绝安装（%s）：%s", preview.Action, preview.Reason)
		}
		return fmt.Errorf("本机拒绝安装：%s", preview.Action)
	}
	var total, resumed int64
	if preview.Action != "synced" {
		m.mu.Lock()
		j.token = preview.Token
		m.mu.Unlock()
		fetch, cleanup := m.relayFetch(j, doc, in)
		defer cleanup()
		err = m.backend.Stage(j.ctx, doc.Image, preview.Token, func(scratch factorynative.DistributionScratch) (res error) {
			var sealed []distchunk.SealedSection
			var old []distchunk.Manifest
			var reuse distchunk.FetchFunc
			chunks := doc.Chunks
			if sources := scratch.Sources; sources != nil {
				base := doc.Chunks.Sections[0]
				m.emit(in, report{Phase: "indexing"}, j.ctx)
				local, source, e := indexed(j.ctx, m.cache, *sources, &base)
				if e != nil {
					return e
				}
				if sources.V0.SHA256 != base.Digest.String() || sources.V0.Size != base.Size {
					if doc.Image.Release == nil || scratch.State.V0Digest != doc.Image.BaseIdentity() || len(chunks.Sections) != 2 {
						return errors.New("已有 V0 与同传母盘不匹配")
					}
					chunks.Sections = append([]distchunk.Section(nil), chunks.Sections...)
					chunks.Sections[0] = local.Sections[0]
				}
				sealed = []distchunk.SealedSection{{SectionSource: elements(*sources)[0], Digest: chunks.Sections[0].Digest}}
				old = []distchunk.Manifest{local}
				reuse = source.ReadChunk
			}
			root := chunks.Root()
			plan, e := distchunk.PlanReceive(chunks, root, sealed...)
			if e != nil {
				return e
			}
			if uint64(plan.JournalBytes) > scratch.FreeBytes {
				return errors.New("接收缓存空间不足")
			}
			delta, e := plan.Delta(old...)
			if e != nil {
				return e
			}
			total = delta.DownloadBytes
			receiver, e := distchunk.OpenReceiverContext(j.ctx, scratch.Path, chunks, root, sealed...)
			if e != nil {
				return e
			}
			defer func() { res = errors.Join(res, receiver.Close()) }()
			j.serving.Lock()
			j.read = approvedRelayReader(doc.Chunks, receiver.ReadChunk, reuse)
			j.serving.Unlock()
			defer func() { j.serving.Lock(); j.read = nil; j.serving.Unlock() }()
			update := func() {
				p := receiver.Progress()
				m.emit(in, report{Phase: "receiving", Done: min(total, p.DownloadBytes), Total: total, Resumed: p.ResumedBytes}, j.ctx)
			}
			update()
			stop := make(chan struct{})
			stopped := make(chan struct{})
			go func() {
				defer close(stopped)
				tick := time.NewTicker(500 * time.Millisecond)
				defer tick.Stop()
				for {
					select {
					case <-stop:
						return
					case <-j.ctx.Done():
						return
					case <-tick.C:
						update()
					}
				}
			}()
			e = receiver.Receive(j.ctx, fetch, reuse)
			close(stop)
			<-stopped
			if e != nil {
				return e
			}
			progress := receiver.Progress()
			total = progress.DownloadBytes
			m.emit(in, report{Phase: "verifying", Done: total, Total: total, Resumed: progress.ResumedBytes}, j.ctx)
			err := receiver.Verify(j.ctx)
			resumed = receiver.Progress().ResumedBytes
			if err != nil {
				m.mu.Lock()
				m.view.Resumed = resumed
				m.mu.Unlock()
				return err
			}
			if len(doc.Roster) > 1 && (doc.Topology == "p2p" || m.node.Peer() != doc.Roster[len(doc.Roster)-1]) {
				return wait(j.ctx, 900*time.Millisecond)
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	m.emit(in, report{Phase: "installing", Done: total, Total: total, Resumed: resumed}, j.ctx)
	receipt, err := m.backend.Install(j.ctx, doc.Image, preview.Token)
	if err != nil {
		return err
	}
	if !receipt.Bootable {
		return errors.New("本机安装未产生可启动回执")
	}
	m.mu.Lock()
	m.local = imageSummary(doc.Image)
	m.history = doc.Image.Release
	m.baseBytes, m.childBytes, m.freeBytes = offer.BaseBytes, offer.ChildBytes, 0
	m.view.Revision = m.local.Revision
	m.mu.Unlock()
	for attempt := 0; attempt < 3; attempt++ {
		err = m.node.SendReceipt(j.ctx, in.Peer, in.Session, pack(receipt))
		if err == nil {
			return nil
		}
		if e := wait(j.ctx, time.Duration(attempt+1)*200*time.Millisecond); e != nil {
			return e
		}
	}
	return fmt.Errorf("本机已提交，但回执未送达；可重新配对补发：%w", err)
}

func approvedRelayReader(manifest distchunk.Manifest, staged, reuse distchunk.FetchFunc) distchunk.FetchFunc {
	if reuse == nil {
		return staged
	}
	allowed := make(map[distchunk.Hash]bool)
	for _, section := range manifest.Sections {
		for _, chunk := range section.Chunks {
			allowed[chunk.Hash] = true
		}
	}
	return func(ctx context.Context, hash distchunk.Hash) (io.ReadCloser, error) {
		if !allowed[hash] {
			return nil, distchunk.ErrChunkUnavailable
		}
		reader, err := staged(ctx, hash)
		if !errors.Is(err, distchunk.ErrChunkUnavailable) {
			return reader, err
		}
		return reuse(ctx, hash)
	}
}
