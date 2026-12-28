package service

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/channel_scheduler/pools"
	"github.com/QuantumNous/new-api/setting/ratio_setting"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestElapsedShortWindow(t *testing.T) {
	if testing.Short() {
		t.Skip("SQLite 24h and 7d replay timings")
	}
	oldRatios := ratio_setting.GroupRatio2JSONString()
	oldRuntime := schedulerPools.Load()
	defer func() { schedulerPools.Store(oldRuntime); _ = ratio_setting.UpdateGroupRatioByJSONString(oldRatios) }()
	require.NoError(t, ratio_setting.UpdateGroupRatioByJSONString(`{"default":1,"flagship":1.5}`))
	for _, days := range []int{1, 7} {
		t.Run(fmt.Sprint(days), func(t *testing.T) {
			dir := privateQualityHistoryTestDir(t)
			db, err := gorm.Open(sqlite.Open(filepath.Join(dir, "scratch.db")), &gorm.Config{})
			require.NoError(t, err)
			rawDB, err := db.DB()
			require.NoError(t, err)
			defer rawDB.Close()
			require.NoError(t, db.AutoMigrate(&model.User{}, &model.Token{}, &model.PoolRecord{}))
			user := model.User{Username: "test-isolated", Role: 1, Status: 1, Group: "flagship", AffCode: "demo-matrix"}
			require.NoError(t, db.Create(&user).Error)
			tok := model.Token{Key: "offlinetest-isolated", Status: 1, UserId: user.Id, Name: "test-key", Group: "flagship", ExpiredTime: -1, UnlimitedQuota: true, ModelLimitsEnabled: true, ModelLimits: "alias"}
			require.NoError(t, db.Create(&tok).Error)
			cfg := pools.Empty(pools.Flagship)
			cfg.Version = 1
			cfg.RoutingVersion = 1
			cfg.Binding = &pools.Binding{Station: "sub-main", GroupID: 1, Group: "flagship", TokenID: tok.Id, Generation: 1}
			v := &poolView{Configs: map[string]pools.Config{cfg.ID: cfg}, Catalog: map[int]pools.CatalogEntry{}}
			count := days * 288
			end := time.UnixMilli(evidenceEpoch + int64(count)*300_000)
			runtime := newPoolRuntime(db)
			runtime.now = func() time.Time { return end }
			runtime.view.Store(v)
			schedulerPools.Store(runtime)
			path := filepath.Join(dir, "history.json")
			t.Setenv("QUALITY_HISTORY_PATH", path)
			b1, b2 := evidenceBinding(), evidenceBinding()
			b2.Channel = 13
			b2.Account = "acct-43"
			q := qualityFile{Schema: 2, Source: "dmit_v2", Synced: end.UnixMilli(), Bindings: []qualityBinding{b1, b2}}
			for _, b := range q.Bindings {
				v.Catalog[b.Channel] = pools.CatalogEntry{ID: b.Channel, Revision: b.Revision, Enabled: true, Supported: true, Mapping: map[string]string{"alias": "actual"}}
			}
			seq := []int{100, 80, 100, 0, 0, 100, 100, 100}
			allRows := []model.PoolRecord{}
			for i := range count {
				id := fmt.Sprint(i)
				e1 := evidenceProbe("p"+id, int64(i)*300_000, seq[i%len(seq)])
				e2 := evidenceProbe("k"+id, int64(i)*300_000, 100)
				e2.qualityBinding = b2
				e1.Available = e1.Observed
				e2.Available = e2.Observed
				q.Events = append(q.Events, e1, e2)
				plan := evidencePlan()
				plan.ID = "p" + id
				plan.Version = 1
				plan.Mapping = "example-mapping"
				plan.Digest = poolHash("fixture", id)
				plan.AsOf = e1.Observed / 1000
				plan.ValidUntil = plan.AsOf + 300
				doc, err := common.Marshal(plan)
				require.NoError(t, err)
				record := model.PoolRecord{KeyHash: poolHash("p", id), EventHash: poolHash("p", id), Kind: "plan", PlanID: plan.ID, PoolID: plan.Pool, Model: plan.Model, Version: 1, Stamp: plan.AsOf, Document: string(doc)}
				event := poolEvent{Phase: "dispatch", Attempt: 1, First: true, Fresh: true, Mode: pools.Active, Decision: "normal", PoolID: cfg.ID, Model: "alias", ChannelID: 12 + i%2, Actual: "actual", Revision: "local-3", DispatchID: "d" + id, RequestID: "r" + id, PlanID: plan.ID, Version: 1, Stamp: e1.Observed + 10_000}
				dispatch, err := common.Marshal(event)
				require.NoError(t, err)
				route := model.PoolRecord{KeyHash: poolHash("d", id), EventHash: poolHash("d", id), Kind: "dispatch", PlanID: plan.ID, PoolID: plan.Pool, Model: plan.Model, Version: 1, Stamp: plan.AsOf + 10, Document: string(dispatch)}
				allRows = append(allRows, record, route)
			}
			require.NoError(t, db.CreateInBatches(allRows, 100).Error)
			file, err := common.Marshal(q)
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(path, file, 0600))
			query, err := common.Marshal(historyWindow{Model: "alias", From: time.UnixMilli(evidenceEpoch), To: end})
			require.NoError(t, err)
			started := time.Now()
			meta, err := PoolShortAction(t.Context(), 17, "F", "short-history", query)
			require.NoError(t, err)
			metaData, err := common.Marshal(meta)
			require.NoError(t, err)
			first := time.Since(started)
			md := meta.(historyMeta)
			require.Equal(t, count*2, md.Valid)
			require.Len(t, md.Accounts, 2)
			var retries []time.Duration
			var responseSize int
			var initial time.Duration
			var payload time.Duration
			for i := range 21 {
				p := pools.ShortDefaults("F")
				if i > 0 {
					p.Alpha = float64(25+i) / 100
				}
				req, err := common.Marshal(shortTrial{ID: md.ID, Base: &cfg.Version, Seq: int64(i), Policy: &p})
				require.NoError(t, err)
				start := time.Now()
				replay, err := PoolShortAction(t.Context(), 17, "F", "short-replay", req)
				require.NoError(t, err)
				calculation := time.Since(start)
				body, err := common.Marshal(replay)
				dt := time.Since(start)
				require.NoError(t, err)
				out := replay.(shortReplay)
				require.Len(t, out.Rows, count)
				require.Len(t, out.Rows[0].Lanes, 2)
				require.Equal(t, 1, out.Rows[0].Lanes[0].Total)
				require.NotNil(t, out.Rows[0].Lanes[0].Adjusted.Feasible)
				if i == 0 {
					responseSize = len(body)
					initial = calculation
					payload = dt
					continue
				}
				retries = append(retries, dt)
			}
			slices.Sort(retries)
			t.Logf("days=%d rows=%d probes=%d file=%d metadata=%d body=%d history=%s calc=%s calc+JSON=%s sum=%s refresh-p50=%s refresh-p95=%s gaps=%v", days, count, len(q.Events), len(file), len(metaData), responseSize, first, initial, payload, first+payload, retries[9], retries[18], md.Gaps)
		})
	}
}
