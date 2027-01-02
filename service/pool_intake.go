package service

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/channel_scheduler/pools"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// Enrolment is separate from monitoring, pricing and routing. Only the private
// worker can request exact approved revisions. No credential is ever attached
// to an alert, a roster row, a quality snapshot, an API DTO or a pool record.
const rosterFact = "v7_roster"
const waitingGroup = "v7_unassigned"

type intakeRef struct {
	ID       int    `json:"id"`
	Revision string `json:"revision"`
}
type intakeScope struct {
	After    int         `json:"after"`
	Approved []intakeRef `json:"approved"`
}

func (s intakeScope) allows(ref intakeRef) bool {
	return s.After > 0 && ref.ID > 0 && pools.ValidID(ref.Revision) && (ref.ID > s.After || slices.Contains(s.Approved, ref))
}

type intakeCredential struct {
	intakeRef
	Base   string   `json:"base"`
	Key    string   `json:"key"`
	Models []string `json:"models"`
}
type intakeSource struct {
	scope intakeScope
	read  func(context.Context, []intakeRef) ([]intakeCredential, error)
}

func gatewayIntake() *intakeSource {
	path := os.Getenv("HC_V7_INTAKE_SOCKET")
	dir := os.Getenv("CREDENTIALS_DIRECTORY")
	if path == "" || !filepath.IsAbs(path) || !filepath.IsAbs(dir) {
		return nil
	}
	var scope intakeScope
	raw, err := os.ReadFile(filepath.Join(dir, "intake.json"))
	if err != nil || len(raw) > 16384 || common.Unmarshal(raw, &scope) != nil || scope.After < 1 || len(scope.Approved) > 128 {
		return nil
	}
	return &intakeSource{scope: scope, read: func(ctx context.Context, refs []intakeRef) ([]intakeCredential, error) {
		return requestEnrolment(ctx, path, refs)
	}}
}

func requestEnrolment(ctx context.Context, path string, refs []intakeRef) ([]intakeCredential, error) {
	fail := errors.New("intake_unavailable")
	raw, err := common.Marshal(refs)
	if err != nil || len(refs) == 0 || len(refs) > 32 || len(raw) > 16384 {
		return nil, fail
	}
	d := net.Dialer{Timeout: 2 * time.Second}
	conn, err := d.DialContext(ctx, "unix", path)
	if err != nil {
		return nil, fail
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	if conn.SetDeadline(time.Now().Add(17*time.Second)) != nil {
		return nil, fail
	}
	if n, err := conn.Write(raw); err != nil || n != len(raw) || conn.(*net.UnixConn).CloseWrite() != nil {
		return nil, fail
	}
	const capBytes = 192 << 10
	answer, err := io.ReadAll(io.LimitReader(conn, capBytes+1))
	defer clear(answer)
	if err != nil || len(answer) > capBytes {
		return nil, fail
	}
	decoder := common.NewJSONStreamDecoder(bytes.NewReader(answer))
	decoder.DisallowUnknownFields()
	var list []intakeCredential
	if decoder.Decode(&list) != nil || decoder.Decode(new(any)) != io.EOF || len(list) > len(refs) {
		return nil, fail
	}
	used := map[int]bool{}
	for _, item := range list {
		if !slices.Contains(refs, item.intakeRef) || used[item.ID] {
			return nil, fail
		}
		used[item.ID] = true
	}
	return list, nil
}

// A roster fact is small, versioned and contains only non-secret metadata.
// Existing V7 IDs are derived from their confirmed mappings, never their names.
type intakeAccount struct {
	intakeRef
	Name      string         `json:"name"`
	Models    []string       `json:"models"`
	First     int64          `json:"first_ms"`
	Updated   int64          `json:"updated_ms"`
	Absent    int64          `json:"absent_ms,omitempty"`
	Removed   int64          `json:"removed_ms,omitempty"`
	Decisions map[int]string `json:"decisions,omitempty"`
	Source    string         `json:"source,omitempty"`
	Channel   int            `json:"channel_id,omitempty"`
	Local     string         `json:"local_revision,omitempty"`
	Problem   string         `json:"problem,omitempty"`
	Version   int64          `json:"version"`
}

func (a intakeAccount) save(tx *gorm.DB) error {
	raw, err := poolDocument(a)
	if err != nil {
		return err
	}
	return tx.Save(&model.PoolFact{FactID: poolHash(rosterFact, a.ID), Kind: rosterFact, Revision: a.Version, Stamp: a.Updated / 1000, Document: raw}).Error
}

func readIntake(tx *gorm.DB) (map[int]intakeAccount, error) {
	var facts []model.PoolFact
	if err := tx.Where("kind = ?", rosterFact).Limit(4097).Find(&facts).Error; err != nil {
		return nil, err
	}
	if len(facts) > 4096 {
		return nil, errors.New("intake_limit")
	}
	out := map[int]intakeAccount{}
	for _, fact := range facts {
		var entry intakeAccount
		if common.UnmarshalJsonStr(fact.Document, &entry) != nil || entry.ID <= 0 || entry.Version != fact.Revision || fact.FactID != poolHash(rosterFact, entry.ID) {
			return nil, errors.New("intake_invalid")
		}
		out[entry.ID] = entry
	}
	return out, nil
}

func intakeName(label string, id int) string {
	label = strings.TrimSpace(label)
	if label == "" || utf8.RuneCountInString(label) > 96 || sourceLabelSecret.MatchString(label) || strings.IndexFunc(label, func(r rune) bool { return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) }) >= 0 {
		return "DMIT1 #" + strconv.Itoa(id)
	}
	return label
}

func intakeFresh(f *qualityFile, now time.Time) bool {
	if f == nil || !f.RemoteFeed || f.Schema != replaySchema || f.research || f.MonitorCohort || f.Source != "dmit_v2" || f.Synced < now.Add(-3*time.Minute).UnixMilli() || f.Synced > now.UnixMilli() {
		return false
	}
	if f.file != nil {
		info, err := os.Lstat(f.path)
		return err == nil && info.Mode().IsRegular() && os.SameFile(f.file, info) && info.Size() == f.file.Size() && info.ModTime() == f.file.ModTime()
	}
	return true
}

func activeRoster(f *qualityFile) (map[int]intakeAccount, error) {
	out := map[int]intakeAccount{}
	for _, line := range f.Remote {
		if line.Until != 0 {
			continue
		}
		if line.Latest == nil || line.Channel <= 0 || !pools.ValidID(line.Revision) {
			return nil, errors.New("intake_invalid")
		}
		a, ok := out[line.Channel]
		label := intakeName(line.Latest.Name, line.Channel)
		if !ok {
			a = intakeAccount{intakeRef: intakeRef{line.Channel, line.Revision}, Name: label, First: f.Synced}
		} else if a.Name != label || a.Revision != line.Revision || slices.Contains(a.Models, line.Model) {
			return nil, errors.New("intake_invalid")
		}
		a.Models = append(a.Models, line.Model)
		slices.Sort(a.Models)
		out[line.Channel] = a
	}
	return out, nil
}

// Two different, fresh full observations at least 45s apart are necessary
// before the UI can offer removal. Losing one model is not losing an account.
func reconcileRoster(prior, current map[int]intakeAccount, ms int64) []intakeAccount {
	var changes []intakeAccount
	for id, next := range current {
		old, ok := prior[id]
		if ok {
			if ms <= old.Updated {
				continue
			}
			if old.Absent == 0 && old.Revision == next.Revision && old.Name == next.Name && slices.Equal(old.Models, next.Models) {
				continue
			}
			next.First, next.Channel, next.Local, next.Source = old.First, old.Channel, old.Local, old.Source
			next.Problem = old.Problem
			if old.Revision != next.Revision || old.Decisions[old.Channel] == "deleted" {
				next.Problem = "revision_changed"
			}
		}
		next.Updated, next.Version = ms, old.Version+1
		changes = append(changes, next)
	}
	for id, old := range prior {
		if _, present := current[id]; present || old.Removed != 0 || ms <= old.Updated {
			continue
		}
		if old.Absent == 0 {
			old.Absent = ms
		} else if ms-old.Absent >= 45000 {
			old.Removed = ms
		} else {
			continue
		}
		old.Version++
		old.Updated = ms
		changes = append(changes, old)
	}
	return changes
}

func rosterLinks(v *poolView, id int) map[int][]pools.QualityMapping {
	links := map[int][]pools.QualityMapping{}
	for _, pid := range pools.IDs {
		cfg := v.Configs[pid]
		for _, m := range cfg.QualityMappings {
			// Sharing scores conveys neither ownership nor deletion rights.
			if cfg.Binding != nil && m.Generation == cfg.Binding.Generation && m.Remote == id && m.Until == 0 && m.QualityOnlyRevision == "" {
				links[m.Channel] = append(links[m.Channel], m)
			}
		}
	}
	return links
}

func (a intakeAccount) needsCredential(v *poolView, src *intakeSource) bool {
	return src != nil && src.scope.allows(a.intakeRef) && a.Absent == 0 && a.Channel == 0 && a.Problem == "" && len(rosterLinks(v, a.ID)) == 0
}

// No automatic creation of an ability or group policy. A separate explicit
// administrator transaction is the only transition to a routable channel.
func (r *poolRuntime) addWaiting(tx *gorm.DB, a *intakeAccount, c intakeCredential, now time.Time) error {
	base := strings.TrimSuffix(strings.TrimRight(c.Base, "/"), "/v1")
	src := sourceAccount{Base: base}
	models := slices.Sorted(slices.Values(c.Models))
	if c.intakeRef != a.intakeRef || len(c.Key) < 8 || len(c.Key) > 4096 || strings.IndexFunc(c.Key, func(r rune) bool { return r < 33 || r > 126 }) >= 0 ||
		!strings.HasPrefix(base, "https://") || src.sourceID() == "" || len(models) == 0 || len(models) > 32 || !slices.Equal(models, a.Models) ||
		strings.Contains(strings.ToLower(base), strings.ToLower(c.Key)) || strings.Contains(a.Name, c.Key) {
		return errors.New("intake_invalid")
	}
	for _, name := range models {
		if !sourceModel.MatchString(name) || !sourceTextModel(name) || strings.TrimSpace(name) != name || strings.Contains(strings.ToLower(name), "sk-") {
			return errors.New("intake_invalid")
		}
	}
	ch := model.Channel{Type: constant.ChannelTypeOpenAI, Status: common.ChannelStatusManuallyDisabled, Name: a.Name, Key: c.Key, BaseURL: &base,
		Models: strings.Join(models, ","), Group: waitingGroup, ModelMapping: common.GetPointer("{}"), CreatedTime: now.Unix(),
		Weight: common.GetPointer(uint(10)), Priority: common.GetPointer(int64(1)), AutoBan: common.GetPointer(0), Setting: common.GetPointer("{}"), OtherSettings: "{}"}
	secretDB := tx.Session(&gorm.Session{Logger: logger.Discard})
	var n int64
	if err := secretDB.Model(&model.Channel{}).Where(map[string]any{"key": ch.Key}).Count(&n).Error; err != nil {
		return errors.New("source_create_failed")
	}
	if n != 0 {
		a.Problem = "duplicate_credential"
		return nil
	}
	if err := secretDB.Create(&ch).Error; err != nil {
		return errors.New("source_create_failed")
	}
	rev := model.PoolCredential{ChannelID: ch.Id, Marker: r.pseudonym("credential", ch.Id, schedulerCredentialFingerprint(&ch)), Revision: uuid.NewString()}
	if err := tx.Create(&rev).Error; err != nil {
		return err
	}
	a.Channel, a.Local, a.Source = ch.Id, rev.Revision, src.sourceID()
	return storePoolRecord(tx, model.PoolRecord{Kind: "audit", Reason: "intake-received", KeyHash: poolHash("intake", a.ID, a.Revision, a.Version), Stamp: now.Unix(), ChannelID: ch.Id},
		map[string]any{"action": "intake-received", "monitor_id": a.ID, "channel_id": ch.Id, "models": models, "enabled": false})
}

func (r *poolRuntime) updateRoster(ctx context.Context, f *qualityFile, src *intakeSource) error {
	if !r.requireActive || common.QualityLab || !r.leader() || !intakeFresh(f, r.now()) {
		return errors.New("monitor_unavailable")
	}
	current, err := activeRoster(f)
	if err != nil {
		return err
	}
	prior, err := readIntake(r.db.WithContext(ctx))
	if err != nil {
		return err
	}
	next := reconcileRoster(prior, current, f.Synced)
	for _, item := range next {
		prior[item.ID] = item
	}
	if len(prior) > 4096 {
		return errors.New("intake_limit")
	}
	v := r.view.Load()
	var refs []intakeRef
	for _, a := range prior {
		if a.Updated <= f.Synced && current[a.ID].intakeRef == a.intakeRef && a.needsCredential(v, src) {
			refs = append(refs, a.intakeRef)
		}
	}
	sort.Slice(refs, func(i, j int) bool { return refs[i].ID < refs[j].ID })
	var items []intakeCredential
	var transfer error
	if len(refs) > 0 {
		refs = refs[:min(len(refs), 32)]
		items, transfer = src.read(ctx, refs)
		if transfer != nil {
			items = nil
		}
	}
	if len(items) == 0 && len(next) == 0 {
		return transfer
	}
	// Do not hold a routing or database lock while contacting the private socket.
	r.mutation.Lock()
	defer r.mutation.Unlock()
	if r.replays.replay.Load() != f || !intakeFresh(f, r.now()) {
		return errors.New("monitor_revision")
	}
	err = r.transaction(func(tx *gorm.DB) error {
		tx = tx.WithContext(ctx)
		saved, err := readIntake(tx)
		if err != nil {
			return err
		}
		patch := reconcileRoster(saved, current, f.Synced)
		for _, item := range patch {
			if err := item.save(tx); err != nil {
				return err
			}
			saved[item.ID] = item
		}
		if len(saved) > 4096 {
			return errors.New("intake_limit")
		}
		locked, err := readPoolControls(tx)
		if err != nil {
			return err
		}
		for _, item := range items {
			a := saved[item.ID]
			if a.Updated > f.Synced || current[a.ID].intakeRef != item.intakeRef || a.intakeRef != item.intakeRef || !slices.Contains(refs, a.intakeRef) || !a.needsCredential(locked, src) {
				continue
			}
			if err := r.addWaiting(tx, &a, item, r.now()); err != nil {
				if err.Error() != "intake_invalid" {
					return err
				}
				a.Problem = "invalid_credential"
			}
			a.Version++
			if err := a.save(tx); err != nil {
				return err
			}
		}
		if r.replays.replay.Load() != f || !intakeFresh(f, r.now()) {
			return errors.New("monitor_revision")
		}
		return nil
	})
	if err != nil {
		return err
	}
	if len(items) > 0 {
		if err := r.reload(); err != nil {
			return err
		}
	}
	return transfer
}

func (r *poolRuntime) watchRoster(ctx context.Context) {
	src := gatewayIntake()
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	var last int64
	var failed bool
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			f := r.replays.replay.Load()
			if f == nil || last >= f.Synced || !r.leader() || !intakeFresh(f, r.now()) {
				continue
			}
			attempt, cancel := context.WithTimeout(ctx, 20*time.Second)
			err := r.updateRoster(attempt, f, src)
			cancel()
			if ctx.Err() != nil {
				return
			}
			if err == nil || err.Error() != "monitor_revision" {
				last = f.Synced
			}
			if err != nil && !failed {
				common.SysError("V7 account synchronisation deferred")
			}
			failed = err != nil
		}
	}
}
