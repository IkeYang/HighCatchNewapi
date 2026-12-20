package service

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	channelscheduler "github.com/QuantumNous/new-api/pkg/channel_scheduler"
	"github.com/QuantumNous/new-api/pkg/jsplugin"
	quarantine "github.com/QuantumNous/new-api/pkg/upstream_quarantine"
	kitdto "github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/mysql"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/schema"
)

func TestSchedulerTextProbesRespectModelCapabilitiesAndMapping(t *testing.T) {
	channel := &model.Channel{Type: constant.ChannelTypeOpenAI, Models: "gpt-6-astra,codex-auto-review,text-embedding-3-small,whisper-1,gpt-image-1,art-alias", ModelMapping: common.GetPointer(`{"art-alias":"gpt-image-1"}`)}
	assert.Equal(t, map[string]string{"gpt-6-astra": "/v1/chat/completions", "codex-auto-review": "/v1/responses"}, schedulerTextProbePaths(channel))
	channel.Models = "friendly,gpt-6-astra,loop,gpt-4o"
	channel.ModelMapping = common.GetPointer(`{"friendly":"middle","middle":"gpt-6-astra","loop":"loop-two","loop-two":"loop"}`)
	assert.Equal(t, map[string]string{"friendly": "gpt-6-astra", "gpt-6-astra": "gpt-6-astra", "gpt-4o": "gpt-4o"}, schedulerProbeUpstreamModels(channel))
	assert.Equal(t, map[string]string{"friendly": "/v1/chat/completions", "gpt-6-astra": "/v1/chat/completions"}, schedulerTextProbePaths(channel))
	channel.Type = constant.ChannelTypeTaskPlugin
	assert.Empty(t, schedulerTextProbePaths(channel))
}

func TestSchedulerRegistryDatabaseMatrix(t *testing.T) {
	for _, dialect := range []string{"sqlite", "mysql", "postgres"} {
		t.Run(dialect, func(t *testing.T) {
			var driver gorm.Dialector
			switch dialect {
			case "sqlite":
				driver = sqlite.Open(filepath.Join(t.TempDir(), "registry.db"))
			case "mysql":
				dsn := os.Getenv("TEST_MYSQL_DSN")
				if dsn == "" {
					t.Skip("TEST_MYSQL_DSN not configured")
				}
				driver = mysql.Open(dsn)
			case "postgres":
				dsn := os.Getenv("TEST_POSTGRES_DSN")
				if dsn == "" {
					t.Skip("TEST_POSTGRES_DSN not configured")
				}
				driver = postgres.Open(dsn)
			}
			db, err := gorm.Open(driver, &gorm.Config{NamingStrategy: schema.NamingStrategy{TablePrefix: "scheduler_registry_test_"}})
			require.NoError(t, err)
			sqlDB, err := db.DB()
			require.NoError(t, err)
			previousDB, previousEngine := model.DB, channelSchedulerEngine
			model.DB = db
			channelSchedulerEngine = channelscheduler.New(filepath.Join(t.TempDir(), "scheduler.json"))
			t.Setenv("CHANNEL_SCHEDULER_PRICE_PATH", filepath.Join(t.TempDir(), "absent-prices.json"))
			t.Cleanup(func() {
				require.NoError(t, db.Migrator().DropTable(&model.Channel{}))
				model.DB, channelSchedulerEngine = previousDB, previousEngine
				require.NoError(t, sqlDB.Close())
			})
			require.NoError(t, db.AutoMigrate(&model.Channel{}))
			var version string
			query := "SELECT version()"
			if dialect == "sqlite" {
				query = "SELECT sqlite_version()"
			}
			require.NoError(t, db.Raw(query).Scan(&version).Error)
			t.Logf("database=%s version=%s", dialect, version)
			first := &model.Channel{Id: 42001, Name: "first", Type: 1, Key: "test-only", BaseURL: common.GetPointer("http://127.0.0.1/first"), Status: 1, Models: "test-model", Group: "default"}
			first.SetSetting(kitdto.ChannelSettings{AlphaSearchModels: []string{"test-model"}})
			require.NoError(t, db.Create(first).Error)
			stored, err := model.GetChannelById(first.Id, true)
			require.NoError(t, err)
			assert.Equal(t, []string{"test-model"}, stored.GetSetting().AlphaSearchModels)
			require.NoError(t, RefreshChannelScheduler())
			_, err = SetChannelSchedulerPolicy(first.Id, channelscheduler.Policy{Mode: "auto", ManualRate: common.GetPointer(0.2)}, "")
			require.NoError(t, err)
			_, err = SetChannelSchedulerConfig(channelscheduler.Config{Mode: "auto"})
			require.NoError(t, err)
			second := &model.Channel{Id: 42002, Name: "second", Type: 1, Key: "test-only-2", BaseURL: common.GetPointer("http://127.0.0.1/second"), Status: 1, Models: "test-model", Group: "default"}
			require.NoError(t, db.Create(second).Error)
			require.NoError(t, RefreshChannelScheduler())
			_, err = SetChannelSchedulerPolicy(second.Id, channelscheduler.Policy{Mode: "auto", ManualRate: common.GetPointer(0.1)}, "")
			require.NoError(t, err)
			selected, lease, _ := SelectScheduledChannel([]*model.Channel{first, second}, "test-model", nil, 0)
			require.NotNil(t, selected)
			require.NotNil(t, lease)
			assert.Equal(t, second.Id, selected.Id)
			lease.Release()
			// The import gate takes effect before its SQL transaction commits.
			// Neither stale selection nor a prepared background Hi may use it.
			model.SetChannelQuarantined(second.Id, true)
			t.Cleanup(func() { model.SetChannelQuarantined(second.Id, false) })
			selected, lease, _ = SelectScheduledChannel([]*model.Channel{first, second}, "test-model", nil, 0)
			require.NotNil(t, selected)
			assert.Equal(t, first.Id, selected.Id)
			lease.Release()
			pinned, _ := AcquireScheduledCandidate(second, "test-model", true, "default")
			assert.Nil(t, pinned)
			_, probeErr := LoadChannelSchedulerProbeTarget(channelscheduler.RecoveryProbeTask{ChannelID: second.Id})
			assert.EqualError(t, probeErr, "quarantined channel cannot be probed by scheduler")
			model.SetChannelQuarantined(second.Id, false)
			// No refresh first: the last-moment read must reject stale candidates.
			require.NoError(t, db.Model(&model.Channel{}).Where("id = ?", second.Id).Update("status", 2).Error)
			selected, lease, _ = SelectScheduledChannel([]*model.Channel{first, second}, "test-model", nil, 0)
			require.NotNil(t, selected)
			require.NotNil(t, lease)
			assert.Equal(t, first.Id, selected.Id)
			lease.Release()
			require.NoError(t, db.Delete(second).Error)
			require.NoError(t, RefreshChannelScheduler())
			snapshot := channelSchedulerEngine.Snapshot()
			require.Len(t, snapshot.Channels, 1)
			assert.Equal(t, first.Id, snapshot.Channels[0].ID)
			assert.Zero(t, snapshot.Summary.InFlight)
		})
	}
}

func TestQuarantineAdmissionDatabaseMatrix(t *testing.T) {
	for _, dialect := range []string{"sqlite", "mysql", "postgres"} {
		t.Run(dialect, func(t *testing.T) {
			var driver gorm.Dialector
			switch dialect {
			case "sqlite":
				driver = sqlite.Open(filepath.Join(t.TempDir(), "quarantine.db"))
			case "mysql":
				dsn := os.Getenv("TEST_MYSQL_DSN")
				if dsn == "" {
					t.Skip("TEST_MYSQL_DSN not configured")
				}
				driver = mysql.Open(dsn)
			case "postgres":
				dsn := os.Getenv("TEST_POSTGRES_DSN")
				if dsn == "" {
					t.Skip("TEST_POSTGRES_DSN not configured")
				}
				driver = postgres.Open(dsn)
			}
			db, err := gorm.Open(driver, &gorm.Config{NamingStrategy: schema.NamingStrategy{TablePrefix: "quarantine_admission_test_"}})
			require.NoError(t, err)
			sqlDB, err := db.DB()
			require.NoError(t, err)
			previousDB, previousEngine, previousStore, previousMemory := model.DB, channelSchedulerEngine, upstreamQuarantineStore, common.MemoryCacheEnabled
			previousDBType := common.MainDatabaseType()
			model.DB = db
			common.MemoryCacheEnabled = false
			common.SetMainDatabaseType(common.DatabaseType(dialect))
			channelSchedulerEngine = channelscheduler.New(filepath.Join(t.TempDir(), "scheduler.json"))
			upstreamQuarantineStore = quarantine.New(filepath.Join(t.TempDir(), "quarantine.json"))
			t.Setenv("CHANNEL_SCHEDULER_PRICE_PATH", filepath.Join(t.TempDir(), "absent.json"))
			t.Cleanup(func() {
				var ids []int
				_ = db.Model(&model.Channel{}).Pluck("id", &ids).Error
				for _, id := range ids {
					model.SetChannelQuarantined(id, false)
				}
				require.NoError(t, db.Migrator().DropTable(&model.Ability{}, &model.Channel{}))
				model.DB, channelSchedulerEngine, upstreamQuarantineStore, common.MemoryCacheEnabled = previousDB, previousEngine, previousStore, previousMemory
				common.SetMainDatabaseType(previousDBType)
				require.NoError(t, sqlDB.Close())
			})
			require.NoError(t, db.AutoMigrate(&model.Channel{}, &model.Ability{}))
			config := quarantine.Input{DeclaredModels: []string{quarantine.Model}, Name: "new candidate", BaseURL: "https://upstream.example", Key: "test-only-key", Groups: []string{"default", "vip"}, Multiplier: 0.12, Protocol: "responses"}
			item, err := CreateQuarantineUpstream(config, true)
			require.NoError(t, err)
			var count int64
			require.NoError(t, db.Model(&model.Channel{}).Count(&count).Error)
			assert.Zero(t, count, "an unreviewed upstream has no production channel")
			task, err := upstreamQuarantineStore.Claim()
			require.NoError(t, err)
			require.NotNil(t, task)
			require.NoError(t, upstreamQuarantineStore.Complete(*task, quarantine.Result{Success: true, Reason: "completed", HTML: "<html><svg></svg></html>"}))
			_, results, _, err := upstreamQuarantineStore.Results(item.ID, 1, 1)
			require.NoError(t, err)
			admitted, err := ApproveQuarantineUpstream(item.ID, results[0].ID)
			require.NoError(t, err)
			again, err := ApproveQuarantineUpstream(item.ID, results[0].ID)
			require.NoError(t, err)
			assert.Equal(t, admitted.ChannelID, again.ChannelID)
			require.NoError(t, db.Model(&model.Channel{}).Count(&count).Error)
			assert.EqualValues(t, 1, count)
			admittedChannel, err := model.GetChannelById(admitted.ChannelID, true)
			require.NoError(t, err)
			assert.Equal(t, common.ChannelStatusEnabled, admittedChannel.Status)
			assert.Equal(t, "default,vip", admittedChannel.Group)
			// Reconciliation after SQL already completed must preserve a later manual hold.
			marker, _ := admittedChannel.GetOtherInfo()["quarantine_admission_marker"].(string)
			require.True(t, model.UpdateChannelStatus(admitted.ChannelID, "", common.ChannelStatusManuallyDisabled, "later operator hold"))
			replayedID, err := admitQuarantineUpstream(quarantine.Admission{Marker: marker, Config: config})
			require.NoError(t, err)
			assert.Equal(t, admitted.ChannelID, replayedID)
			admittedChannel, err = model.GetChannelById(admitted.ChannelID, true)
			require.NoError(t, err)
			assert.Equal(t, common.ChannelStatusManuallyDisabled, admittedChannel.Status)
			require.NoError(t, DeleteQuarantineRecord(item.ID))
			require.NoError(t, db.Model(&model.Channel{}).Count(&count).Error)
			assert.EqualValues(t, 1, count, "deleting reviewed history preserves the production channel")
			original := &model.Channel{Name: "existing account", Type: constant.ChannelTypeOpenAI, Key: "source-test-key", BaseURL: common.GetPointer("https://existing.example"), Status: common.ChannelStatusEnabled, Models: quarantine.Model + ",alias-model", Group: "default,vip", ModelMapping: common.GetPointer(`{"alias-model":"gpt-6-astra"}`), Priority: common.GetPointer(int64(98)), Weight: common.GetPointer(uint(3)), Tag: common.GetPointer("quarantine-fixture")}
			require.NoError(t, original.Insert())
			policy := channelscheduler.Policy{Mode: "paused", ManualRate: common.GetPointer(0.135), Priority: common.GetPointer(int64(99)), Weight: common.GetPointer(7), MaxConcurrency: 2}
			_, err = SetChannelSchedulerPolicy(original.Id, policy, "fixture")
			require.NoError(t, err)
			imported, err := ImportQuarantineChannel(original.Id, true)
			require.NoError(t, err)
			stored, err := model.GetChannelById(original.Id, true)
			require.NoError(t, err)
			assert.Equal(t, common.ChannelStatusQuarantined, stored.Status)
			formal, err := ChannelSchedulerFormalPoolSnapshot()
			require.NoError(t, err)
			require.Len(t, formal.Channels, 1, "moving to quarantine removes the account from the formal workbench")
			assert.Equal(t, admitted.ChannelID, formal.Channels[0].ID, "ordinary manually disabled accounts remain in the formal pool")
			assert.Equal(t, 1, formal.Summary.Channels)
			internal, err := ChannelSchedulerSnapshot()
			require.NoError(t, err)
			assert.Len(t, internal.Channels, 2, "internal state retains the original account for later recovery")
			plan, err := ChannelSchedulerRoutePlan("alias-model", "default")
			require.NoError(t, err)
			assert.Empty(t, plan.Groups, "quarantined-only models do not appear even as disabled formal candidates")
			assert.True(t, model.IsChannelQuarantined(original.Id))
			assert.False(t, model.UpdateChannelStatus(original.Id, "", common.ChannelStatusEnabled, "manual"))
			require.NoError(t, model.EnableChannelByTag("quarantine-fixture"))
			require.NoError(t, model.UpdateAbilityStatusByTag("quarantine-fixture", true))
			var enabled int64
			require.NoError(t, db.Model(&model.Ability{}).Where("channel_id = ? AND enabled = ?", original.Id, true).Count(&enabled).Error)
			assert.Zero(t, enabled)
			// Even before startup rebuilt the memory gate, a stale Save cannot override status4.
			model.SetChannelQuarantined(original.Id, false)
			require.NoError(t, original.Save())
			stored, err = model.GetChannelById(original.Id, true)
			require.NoError(t, err)
			assert.Equal(t, common.ChannelStatusQuarantined, stored.Status)
			model.SetChannelQuarantined(original.Id, true)
			task, err = upstreamQuarantineStore.Claim()
			require.NoError(t, err)
			require.NotNil(t, task)
			require.NoError(t, upstreamQuarantineStore.Complete(*task, quarantine.Result{Success: true, Reason: "completed", HTML: "<html><svg></svg></html>"}))
			_, results, _, err = upstreamQuarantineStore.Results(imported.ID, 1, 1)
			require.NoError(t, err)
			restored, err := ApproveQuarantineUpstream(imported.ID, results[0].ID)
			require.NoError(t, err)
			assert.Equal(t, original.Id, restored.ChannelID)
			stored, err = model.GetChannelById(original.Id, true)
			require.NoError(t, err)
			assert.Equal(t, original.Models, stored.Models)
			assert.Equal(t, original.GetModelMapping(), stored.GetModelMapping())
			assert.Equal(t, original.Group, stored.Group)
			assert.Equal(t, original.Key, stored.Key)
			assert.Equal(t, common.ChannelStatusEnabled, stored.Status)
			formal, err = ChannelSchedulerFormalPoolSnapshot()
			require.NoError(t, err)
			assert.Len(t, formal.Channels, 2, "reapproval restores formal membership without a duplicate row")
			assert.Equal(t, 2, formal.Summary.Channels)
			plan, err = ChannelSchedulerRoutePlan("alias-model", "default")
			require.NoError(t, err)
			require.Len(t, plan.Groups, 1)
			require.Len(t, plan.Groups[0].Candidates, 1)
			assert.Equal(t, original.Id, plan.Groups[0].Candidates[0].ChannelID)
			snapshot, err := ChannelSchedulerSnapshot()
			require.NoError(t, err)
			for _, ch := range snapshot.Channels {
				if ch.ID == original.Id {
					expected := policy
					expected.Mode = "auto"
					assert.Equal(t, expected, ch.Policy)
				}
			}
			_, err = DeleteQuarantineSource(imported.ID)
			require.ErrorIs(t, err, quarantine.ErrNotReviewable, "an already admitted account can never be deleted through an old quarantine action")
			stored, err = model.GetChannelById(original.Id, true)
			require.NoError(t, err)
			assert.Equal(t, common.ChannelStatusEnabled, stored.Status)
			approvedMarker, _ := stored.GetOtherInfo()["quarantine_admission_marker"].(string)
			require.Error(t, model.DeleteQuarantinedChannel(original.Id, approvedMarker), "SQL guard refuses a formal channel independently of the store lock")
			deletable := &model.Channel{Name: "delete isolated original", Type: constant.ChannelTypeOpenAI, Key: "delete-test-key", BaseURL: common.GetPointer("https://delete.example"), Status: common.ChannelStatusEnabled, Models: quarantine.Model, Group: "default"}
			require.NoError(t, deletable.Insert())
			toDelete, err := ImportQuarantineChannel(deletable.Id, true)
			require.NoError(t, err)
			capabilities := []quarantine.Upstream{toDelete}
			require.NoError(t, DecorateQuarantineSources(capabilities))
			assert.True(t, capabilities[0].CanDeleteSource)
			require.ErrorIs(t, DeleteQuarantineRecord(toDelete.ID), quarantine.ErrNotReviewable, "default deletion must not silently delete the original account")
			deleteSource, err := model.GetChannelById(deletable.Id, true)
			require.NoError(t, err)
			originalInfo := deleteSource.OtherInfo
			require.NoError(t, db.Model(&model.Channel{}).Where("id = ?", deletable.Id).Update("other_info", `{}`).Error)
			_, err = DeleteQuarantineSource(toDelete.ID)
			require.ErrorIs(t, err, quarantine.ErrNotReviewable, "a mismatched review marker cannot delete another source")
			_, err = model.GetChannelById(deletable.Id, true)
			require.NoError(t, err)
			require.NoError(t, db.Model(&model.Channel{}).Where("id = ?", deletable.Id).Update("other_info", originalInfo).Error)
			deletedID, err := DeleteQuarantineSource(toDelete.ID)
			require.NoError(t, err)
			assert.Equal(t, deletable.Id, deletedID)
			_, err = model.GetChannelById(deletable.Id, true)
			require.ErrorIs(t, err, gorm.ErrRecordNotFound)
			_, _, _, err = upstreamQuarantineStore.Results(toDelete.ID, 1, 1)
			require.ErrorIs(t, err, quarantine.ErrNotFound)
			var remainingAbilities int64
			require.NoError(t, db.Model(&model.Ability{}).Where("channel_id = ?", deletable.Id).Count(&remainingAbilities).Error)
			assert.Zero(t, remainingAbilities)
			assert.False(t, model.IsChannelQuarantined(deletable.Id))
			stale, err := ImportQuarantineChannel(original.Id, true)
			require.NoError(t, err)
			task, err = upstreamQuarantineStore.Claim()
			require.NoError(t, err)
			require.NotNil(t, task)
			require.NoError(t, upstreamQuarantineStore.Complete(*task, quarantine.Result{Success: true, Reason: "completed", HTML: "<html><svg></svg></html>"}))
			_, results, _, err = upstreamQuarantineStore.Results(stale.ID, 1, 1)
			require.NoError(t, err)
			require.NoError(t, db.Model(&model.Channel{}).Where("id = ?", original.Id).Update("key", "rotated-outside-controller").Error)
			_, err = ApproveQuarantineUpstream(stale.ID, results[0].ID)
			require.ErrorIs(t, err, quarantine.ErrNotReviewable)
			state, _, _, err := upstreamQuarantineStore.Results(stale.ID, 1, 1)
			require.NoError(t, err)
			assert.Equal(t, "pending", state.Status, "ordinary validation failure must not strand admitting state")
			require.NoError(t, original.Delete())
			require.NoError(t, DeleteQuarantineRecord(stale.ID))
			assert.False(t, model.IsChannelQuarantined(original.Id))
			// Existing OAuth entries used to be permanently marked unsupported.
			// Upgrade their capability while retaining pause, identity and proxy.
			proxyURL := "http://fixture:password@127.0.0.1:19993"
			setting, err := common.Marshal(map[string]string{"proxy": proxyURL})
			require.NoError(t, err)
			oauth := &model.Channel{Name: "oauth quarantine", Type: constant.ChannelTypeCodex, Key: `{"access_token":"expired-access","refresh_token":"fixture-refresh","account_id":"fixture-account","expired":"2020-01-01T00:00:00Z","private_extra":"preserved"}`, BaseURL: common.GetPointer("https://chatgpt.com"), Setting: common.GetPointer(string(setting)), Status: common.ChannelStatusManuallyDisabled, Models: quarantine.Model, Group: "default", ModelMapping: common.GetPointer(`{"alias":"gpt-6-astra"}`)}
			require.NoError(t, oauth.Insert())
			rate := 1.25
			_, err = SetChannelSchedulerPolicy(oauth.Id, channelscheduler.Policy{Mode: "auto", ManualRate: &rate, MaxConcurrency: 4}, "oauth_fixture")
			require.NoError(t, err)
			legacy, err := upstreamQuarantineStore.Import(oauth.Id, quarantineSourceFingerprint(oauth), quarantine.Input{Name: oauth.Name, BaseURL: oauth.GetBaseURL(), Groups: []string{"default"}, Protocol: "responses", DeclaredModels: []string{quarantine.Model}}, false, disableQuarantineSource, "probe_protocol_unsupported")
			require.NoError(t, err)
			_, err = upstreamQuarantineStore.SetPaused(legacy.ID, false)
			require.Error(t, err)
			_, err = QuarantineProbeModelTargets()
			require.NoError(t, err)
			legacy, _, _, err = upstreamQuarantineStore.Results(legacy.ID, 1, 1)
			require.NoError(t, err)
			assert.Empty(t, legacy.MonitoringUnavailableReason)
			assert.Equal(t, "paused", legacy.Status)
			_, err = upstreamQuarantineStore.SetPaused(legacy.ID, false)
			require.NoError(t, err)
			task, err = upstreamQuarantineStore.Claim()
			require.NoError(t, err)
			require.NotNil(t, task)
			require.Equal(t, legacy.ID, task.ID)
			oldTask := *task
			client, err := GetHttpClientWithProxy(proxyURL)
			require.NoError(t, err)
			transport := client.Transport
			t.Cleanup(func() { client.Transport = transport; InvalidateProxyClient(proxyURL) })
			refreshCalls := 0
			client.Transport = quarantineOAuthRoundTripper(func(request *http.Request) (*http.Response, error) {
				refreshCalls++
				assert.Equal(t, codexOAuthTokenURL, request.URL.String())
				require.NoError(t, request.ParseForm())
				assert.Equal(t, "fixture-refresh", request.PostForm.Get("refresh_token"))
				return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"access_token":"rotated-access","refresh_token":"rotated-refresh","expires_in":3600}`)), Request: request}, nil
			})
			target, err := PrepareQuarantineProbe(context.Background(), task)
			require.NoError(t, err)
			assert.Equal(t, 1, refreshCalls)
			assert.Equal(t, proxyURL, target.GetSetting().Proxy)
			assert.True(t, upstreamQuarantineStore.Valid(*task))
			assert.False(t, upstreamQuarantineStore.Valid(oldTask), "pre-rotation results cannot replace refreshed proof")
			require.NoError(t, upstreamQuarantineStore.Complete(oldTask, quarantine.Result{Success: true, Reason: "completed", HTML: "<html><svg></svg></html>"}))
			_, results, _, err = upstreamQuarantineStore.Results(legacy.ID, 1, 1)
			require.NoError(t, err)
			assert.Empty(t, results)
			stored, err = model.GetChannelById(oauth.Id, true)
			require.NoError(t, err)
			var saved map[string]any
			require.NoError(t, common.UnmarshalJsonStr(stored.Key, &saved))
			assert.Equal(t, "rotated-access", saved["access_token"])
			assert.Equal(t, "rotated-refresh", saved["refresh_token"])
			assert.Equal(t, "preserved", saved["private_extra"])
			expiry, err := time.Parse(time.RFC3339, saved["expired"].(string))
			require.NoError(t, err)
			assert.True(t, expiry.After(time.Now()))
			assert.Equal(t, common.ChannelStatusQuarantined, stored.Status)
			assert.Equal(t, *oauth.ModelMapping, *stored.ModelMapping)
			require.NoError(t, db.Model(&model.Ability{}).Where("channel_id = ? AND enabled = ?", oauth.Id, true).Count(&count).Error)
			assert.Zero(t, count)
			_, err = PrepareQuarantineProbe(context.Background(), task)
			require.NoError(t, err)
			assert.Equal(t, 1, refreshCalls, "fresh token is reused")
			snapshot, err = ChannelSchedulerSnapshot()
			require.NoError(t, err)
			for _, current := range snapshot.Channels {
				if current.ID == oauth.Id {
					require.NotNil(t, current.Policy.ManualRate)
					assert.Equal(t, rate, *current.Policy.ManualRate)
					assert.Equal(t, 4, current.Policy.MaxConcurrency)
				}
			}
			_, _, err = RefreshCodexChannelCredential(context.Background(), oauth.Id, CodexCredentialRefreshOptions{})
			require.Error(t, err, "ordinary refresh cannot invalidate quarantine fingerprints")
			_, err = upstreamQuarantineStore.SetPaused(legacy.ID, true)
			require.NoError(t, err)
			_, err = PrepareQuarantineProbe(context.Background(), task)
			require.Error(t, err)
			assert.Equal(t, 1, refreshCalls, "paused task cannot refresh or generate")
			_, err = upstreamQuarantineStore.SetPaused(legacy.ID, false)
			require.NoError(t, err)
			task, err = upstreamQuarantineStore.Claim()
			require.NoError(t, err)
			require.NotNil(t, task)
			require.NoError(t, upstreamQuarantineStore.Complete(*task, quarantine.Result{Success: true, Reason: "completed", HTML: "<html><svg></svg></html>"}))
			_, results, _, err = upstreamQuarantineStore.Results(legacy.ID, 1, 1)
			require.NoError(t, err)
			approved, err := ApproveQuarantineUpstream(legacy.ID, results[0].ID)
			require.NoError(t, err)
			assert.Equal(t, oauth.Id, approved.ChannelID, "review restores the original OAuth account")
			stored, err = model.GetChannelById(oauth.Id, true)
			require.NoError(t, err)
			assert.Equal(t, constant.ChannelTypeCodex, stored.Type)
			assert.Equal(t, proxyURL, stored.GetSetting().Proxy)
			assert.Equal(t, common.ChannelStatusEnabled, stored.Status)
			// Editing preserves private credentials and unrelated settings, keeps
			// the source isolated, and invalidates both old and in-flight proof.
			settings, err := common.Marshal(map[string]any{"proxy": proxyURL, "future_extension": map[string]bool{"keep": true}, "responses_websocket_enabled": true})
			require.NoError(t, err)
			require.NoError(t, db.Model(&model.Channel{}).Where("id = ?", oauth.Id).Update("setting", string(settings)).Error)
			editable, err := ImportQuarantineChannel(oauth.Id, true)
			require.NoError(t, err)
			task, err = upstreamQuarantineStore.Claim()
			require.NoError(t, err)
			require.NotNil(t, task)
			require.NoError(t, upstreamQuarantineStore.Complete(*task, quarantine.Result{Success: true, Reason: "completed", HTML: "<html><svg></svg></html>"}))
			_, err = upstreamQuarantineStore.SetPaused(editable.ID, false)
			require.NoError(t, err)
			task, err = upstreamQuarantineStore.Claim()
			require.NoError(t, err)
			require.NotNil(t, task)
			oldRun := *task
			edit, err := GetQuarantineEditConfig(editable.ID)
			require.NoError(t, err)
			public, err := common.Marshal(edit)
			require.NoError(t, err)
			assert.NotContains(t, string(public), "rotated-access")
			assert.NotContains(t, string(public), "rotated-refresh")
			assert.NotContains(t, string(public), "fixture:password")
			assert.True(t, edit.HasKey)
			assert.True(t, edit.Proxy.HasPassword)
			assert.Equal(t, "oauth", edit.CredentialKind)
			blank := ""
			newName := "edited oauth"
			host := "proxy.changed.example"
			username := "new-user"
			newPort := 3128
			proxyEnabled := true
			newRate := 1.5
			concurrency := 7
			priority := int64(-5)
			weight := 0
			updated, err := UpdateQuarantineConfig(editable.ID, QuarantineEditInput{Revision: &edit.Revision, Name: &newName, Key: &blank, Multiplier: &newRate, MaxConcurrency: &concurrency, Priority: &priority, Weight: &weight, Proxy: &QuarantineProxyPatch{Enabled: &proxyEnabled, Host: &host, Port: &newPort, Username: &username, Password: &blank}})
			require.NoError(t, err)
			assert.Equal(t, "pending", updated.Status)
			assert.Equal(t, newName, updated.Name)
			assert.False(t, upstreamQuarantineStore.Valid(oldRun))
			require.NoError(t, upstreamQuarantineStore.Complete(oldRun, quarantine.Result{Success: true, Reason: "completed", HTML: "<html><svg></svg></html>"}))
			_, history, _, err := upstreamQuarantineStore.Results(editable.ID, 1, 12)
			require.NoError(t, err)
			require.Len(t, history, 1)
			assert.False(t, history[0].CanApprove)
			assert.NotEmpty(t, history[0].HTML)
			_, err = ApproveQuarantineUpstream(editable.ID, history[0].ID)
			require.ErrorIs(t, err, quarantine.ErrNotReviewable)
			_, err = UpdateQuarantineConfig(editable.ID, QuarantineEditInput{Revision: &edit.Revision, Name: common.GetPointer("stale form")})
			require.ErrorIs(t, err, quarantine.ErrNotReviewable)
			stored, err = model.GetChannelById(oauth.Id, true)
			require.NoError(t, err)
			assert.Equal(t, common.ChannelStatusQuarantined, stored.Status)
			assert.Contains(t, stored.Key, "rotated-access")
			assert.Contains(t, stored.Key, "rotated-refresh")
			parsed, err := url.Parse(stored.GetSetting().Proxy)
			require.NoError(t, err)
			secret, hasSecret := parsed.User.Password()
			assert.True(t, hasSecret)
			assert.Equal(t, "password", secret)
			assert.Equal(t, username, parsed.User.Username())
			assert.Equal(t, host, parsed.Hostname())
			var retained map[string]any
			require.NoError(t, common.UnmarshalJsonStr(*stored.Setting, &retained))
			assert.Equal(t, map[string]any{"keep": true}, retained["future_extension"])
			require.NoError(t, db.Model(&model.Ability{}).Where("channel_id = ? AND enabled = ?", oauth.Id, true).Count(&count).Error)
			assert.Zero(t, count)
			freshEdit, err := GetQuarantineEditConfig(editable.ID)
			require.NoError(t, err)
			assert.Equal(t, concurrency, freshEdit.MaxConcurrency)
			assert.Equal(t, newRate, freshEdit.Multiplier)
			assert.Equal(t, priority, freshEdit.Priority)
			assert.Zero(t, freshEdit.Weight)
			_, err = UpdateQuarantineConfig(editable.ID, QuarantineEditInput{Revision: &freshEdit.Revision, Multiplier: common.GetPointer(0.0)})
			require.Error(t, err, "known positive price cannot become an invalid manual zero")
			policyOnly := concurrency + 1
			_, err = UpdateQuarantineConfig(editable.ID, QuarantineEditInput{Revision: &freshEdit.Revision, MaxConcurrency: &policyOnly})
			require.NoError(t, err, "policy-only edit works when SQL columns are unchanged")
			freshEdit, err = GetQuarantineEditConfig(editable.ID)
			require.NoError(t, err)
			assert.Equal(t, policyOnly, freshEdit.MaxConcurrency)
			badJSON := "{not a credential}"
			_, err = UpdateQuarantineConfig(editable.ID, QuarantineEditInput{Revision: &freshEdit.Revision, Key: &badJSON})
			require.Error(t, err)
			disabled := false
			_, err = UpdateQuarantineConfig(editable.ID, QuarantineEditInput{Revision: &freshEdit.Revision, Key: &blank, Proxy: &QuarantineProxyPatch{Enabled: &disabled}})
			require.NoError(t, err)
			freshEdit, err = GetQuarantineEditConfig(editable.ID)
			require.NoError(t, err)
			assert.False(t, freshEdit.Proxy.Enabled)
			replacement := `{"access_token":"replacement-access","refresh_token":"replacement-refresh","chatgpt_account_id":"replacement-account","expires_at":"2035-01-01T00:00:00Z"}`
			_, err = UpdateQuarantineConfig(editable.ID, QuarantineEditInput{Revision: &freshEdit.Revision, Key: &replacement})
			require.NoError(t, err)
			stored, err = model.GetChannelById(oauth.Id, true)
			require.NoError(t, err)
			saved = map[string]any{}
			require.NoError(t, common.UnmarshalJsonStr(stored.Key, &saved))
			assert.Equal(t, "replacement-account", saved["account_id"])
			assert.Equal(t, "2035-01-01T00:00:00Z", saved["expired"])
			_, err = upstreamQuarantineStore.SetPaused(editable.ID, true)
			require.NoError(t, err)
			freshEdit, err = GetQuarantineEditConfig(editable.ID)
			require.NoError(t, err)
			_, err = UpdateQuarantineConfig(editable.ID, QuarantineEditInput{Revision: &freshEdit.Revision, Name: common.GetPointer("paused edit")})
			require.NoError(t, err)
			freshEdit, err = GetQuarantineEditConfig(editable.ID)
			require.NoError(t, err)
			assert.False(t, freshEdit.MonitoringEnabled)
			// A source-less API-key entry carries its edited proxy through the
			// synthetic probe and eventual channel creation as well.
			standalone, err := CreateQuarantineUpstream(quarantine.Input{Name: "standalone edit", BaseURL: "https://fixture.example", Key: "api-secret", Groups: []string{"default"}, Multiplier: 0.2, Protocol: "responses", DeclaredModels: []string{quarantine.Model}}, false)
			require.NoError(t, err)
			standConfig, err := GetQuarantineEditConfig(standalone.ID)
			require.NoError(t, err)
			newPassword := "new-password"
			protocol := "socks5"
			port := 1080
			_, err = UpdateQuarantineConfig(standalone.ID, QuarantineEditInput{Revision: &standConfig.Revision, MaxConcurrency: &concurrency, Proxy: &QuarantineProxyPatch{Enabled: &proxyEnabled, Protocol: &protocol, Host: &host, Port: &port, Username: &username, Password: &newPassword}})
			require.NoError(t, err)
			_, err = upstreamQuarantineStore.SetPaused(standalone.ID, false)
			require.NoError(t, err)
			task, err = upstreamQuarantineStore.Claim()
			require.NoError(t, err)
			require.NotNil(t, task)
			require.Equal(t, standalone.ID, task.ID)
			probeTarget, err := QuarantineProbeTarget(*task)
			require.NoError(t, err)
			assert.Equal(t, "api-secret", probeTarget.Key)
			assert.Contains(t, probeTarget.GetSetting().Proxy, "new-password")
			require.NoError(t, upstreamQuarantineStore.Complete(*task, quarantine.Result{Success: true, Reason: "completed", HTML: "<html><svg></svg></html>"}))
			_, history, _, err = upstreamQuarantineStore.Results(standalone.ID, 1, 1)
			require.NoError(t, err)
			standAdmitted, err := ApproveQuarantineUpstream(standalone.ID, history[0].ID)
			require.NoError(t, err)
			stored, err = model.GetChannelById(standAdmitted.ChannelID, true)
			require.NoError(t, err)
			assert.Equal(t, probeTarget.GetSetting().Proxy, stored.GetSetting().Proxy)
			unknown := &model.Channel{Name: "unknown rate", Type: constant.ChannelTypeOpenAI, Key: "unknown-price-key", BaseURL: common.GetPointer("https://unknown-price.example"), Status: common.ChannelStatusManuallyDisabled, Models: quarantine.Model, Group: "default"}
			require.NoError(t, unknown.Insert())
			unknownEntry, err := ImportQuarantineChannel(unknown.Id, false)
			require.NoError(t, err)
			unknownConfig, err := GetQuarantineEditConfig(unknownEntry.ID)
			require.NoError(t, err)
			assert.Zero(t, unknownConfig.Multiplier)
			_, err = UpdateQuarantineConfig(unknownEntry.ID, QuarantineEditInput{Revision: &unknownConfig.Revision, Name: common.GetPointer("unknown price preserved"), Multiplier: common.GetPointer(0.0)})
			require.NoError(t, err)
			unknownConfig, err = GetQuarantineEditConfig(unknownEntry.ID)
			require.NoError(t, err)
			assert.Zero(t, unknownConfig.Multiplier)
			assert.False(t, unknownConfig.MonitoringEnabled)
			snapshot, err = ChannelSchedulerSnapshot()
			require.NoError(t, err)
			for _, row := range snapshot.Channels {
				if row.ID == unknown.Id {
					assert.Nil(t, row.Policy.ManualRate)
				}
			}
			priced := &model.Channel{Name: "api-priced", Type: constant.ChannelTypeOpenAI, Key: "api-priced-key", BaseURL: common.GetPointer("https://api-priced.example"), Status: common.ChannelStatusManuallyDisabled, Models: quarantine.Model, Group: "default", Priority: common.GetPointer(int64(5)), Weight: common.GetPointer(uint(6))}
			require.NoError(t, priced.Insert())
			priceData, err := common.Marshal(map[string]any{"channels": []any{map[string]any{"channel_id": priced.Id, "channel_name": priced.Name, "host": "api-priced.example", "credential_fingerprint": schedulerCredentialFingerprint(priced), "status": "ok", "billing_source": "api", "fresh_until": time.Now().Add(time.Hour).Unix(), "billing": map[string]float64{"effective_rate_multiplier": 0.25}}}})
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(os.Getenv("CHANNEL_SCHEDULER_PRICE_PATH"), priceData, 0600))
			pricedPolicy := channelscheduler.Policy{Mode: "auto", Priority: common.GetPointer(int64(8)), Weight: common.GetPointer(9), MaxConcurrency: 3}
			_, err = SetChannelSchedulerPolicy(priced.Id, pricedPolicy, "price fixture")
			require.NoError(t, err)
			pricedEntry, err := ImportQuarantineChannel(priced.Id, false)
			require.NoError(t, err)
			pricedConfig, err := GetQuarantineEditConfig(pricedEntry.ID)
			require.NoError(t, err)
			assert.Equal(t, 0.25, pricedConfig.Multiplier)
			assert.Equal(t, int64(8), pricedConfig.Priority)
			assert.Equal(t, 9, pricedConfig.Weight)
			_, err = UpdateQuarantineConfig(pricedEntry.ID, QuarantineEditInput{Revision: &pricedConfig.Revision, Name: common.GetPointer("metadata-only rename"), Multiplier: &pricedConfig.Multiplier, Priority: &pricedConfig.Priority, Weight: &pricedConfig.Weight, MaxConcurrency: &pricedConfig.MaxConcurrency})
			require.NoError(t, err)
			stored, err = model.GetChannelById(priced.Id, true)
			require.NoError(t, err)
			assert.Equal(t, int64(5), stored.GetPriority())
			assert.Equal(t, 6, stored.GetWeight())
			snapshot, err = ChannelSchedulerSnapshot()
			require.NoError(t, err)
			for _, row := range snapshot.Channels {
				if row.ID == priced.Id {
					assert.Equal(t, pricedPolicy, row.Policy)
					assert.Nil(t, row.Policy.ManualRate)
				}
			}
			pricedConfig, err = GetQuarantineEditConfig(pricedEntry.ID)
			require.NoError(t, err)
			assert.Zero(t, pricedConfig.Multiplier, "expired API-price identity must not reuse the old quarantine display value")
			pricedPolicy.Priority = common.GetPointer(int64(12))
			_, err = SetChannelSchedulerPolicy(priced.Id, pricedPolicy, "concurrent policy change")
			require.NoError(t, err)
			_, err = UpdateQuarantineConfig(pricedEntry.ID, QuarantineEditInput{Revision: &pricedConfig.Revision, Name: common.GetPointer("stale policy form")})
			require.ErrorIs(t, err, quarantine.ErrNotReviewable)
			stored, err = model.GetChannelById(priced.Id, true)
			require.NoError(t, err)
			assert.Equal(t, "metadata-only rename", stored.Name)
		})
	}
}

type quarantineOAuthRoundTripper func(*http.Request) (*http.Response, error)

func TestQuarantineCreateValidatesEditableFieldsAndProxyDefaults(t *testing.T) {
	previous := upstreamQuarantineStore
	upstreamQuarantineStore = quarantine.New(filepath.Join(t.TempDir(), "edit-inputs.json"))
	t.Cleanup(func() { upstreamQuarantineStore = previous })
	for _, tc := range []struct {
		name   string
		change func(*quarantine.Input)
	}{
		{"proxy scheme", func(in *quarantine.Input) { in.Proxy = "ftp://username:private-password@host:21" }},
		{"proxy suffix", func(in *quarantine.Input) { in.Proxy = "http://host:3128/private-path" }},
		{"negative concurrency", func(in *quarantine.Input) { in.MaxConcurrency = -1 }},
		{"priority range", func(in *quarantine.Input) { in.Priority = 1000001 }},
		{"negative weight", func(in *quarantine.Input) { in.Weight = common.GetPointer(-1) }},
		{"model delimiter", func(in *quarantine.Input) { in.Models = []string{"first,second"} }},
		{"mapping cycle", func(in *quarantine.Input) {
			in.Models = []string{"a"}
			in.ModelMapping = map[string]string{"a": "b", "b": "a"}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := quarantine.Input{Name: "invalid creation", BaseURL: "https://fixture.example", Key: "private-key", Groups: []string{"default"}, Multiplier: 1, Protocol: "responses"}
			tc.change(&in)
			_, err := CreateQuarantineUpstream(in, false)
			require.Error(t, err)
			assert.NotContains(t, err.Error(), "private-key")
			assert.NotContains(t, err.Error(), "private-password")
		})
	}
	items, err := upstreamQuarantineStore.List()
	require.NoError(t, err)
	assert.Empty(t, items)
	for _, tc := range []struct {
		raw  string
		port int
	}{{"http://user:private-password@proxy.example", 80}, {"https://proxy.example", 443}, {"socks5://proxy.example", 1080}, {"socks5h://proxy.example", 1080}} {
		view, err := quarantineProxyView(tc.raw)
		require.NoError(t, err)
		assert.Equal(t, tc.port, view.Port)
		encoded, err := common.Marshal(view)
		require.NoError(t, err)
		assert.NotContains(t, string(encoded), "private-password")
	}
}

func (f quarantineOAuthRoundTripper) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}

func TestPinnedTaskPluginChannelTypesUsesPinnedGenerationIndex(t *testing.T) {
	registry := jsplugin.NewRegistry()
	plugin, err := registry.Register(channelSelectTaskPluginSource("legacy-select", constant.ChannelTypeKling), jsplugin.Options{})
	require.NoError(t, err)

	c, _ := gin.CreateTestContext(nil)
	c.Set(jsplugin.ContextKeyPinnedPlugin, jsplugin.PinnedPlugin{
		Generation: registry.Generation(),
		Plugin:     plugin,
	})

	types, keys := pinnedTaskPluginIdentities(c, "legacy-select")
	assert.Equal(t, []int{constant.ChannelTypeKling}, types)
	assert.Equal(t, []string{"legacy-select"}, keys)
	types, keys = pinnedTaskPluginIdentities(c, "another-plugin")
	assert.Empty(t, types)
	assert.Empty(t, keys)
	types, keys = pinnedTaskPluginIdentities(nil, "legacy-select")
	assert.Empty(t, types)
	assert.Empty(t, keys)
}

func TestPinnedTaskPluginChannelTypesLeavesGenericChannelsKeyed(t *testing.T) {
	registry := jsplugin.NewRegistry()
	plugin, err := registry.Register(channelSelectTaskPluginSource("generic-select", constant.ChannelTypeTaskPlugin), jsplugin.Options{})
	require.NoError(t, err)

	c, _ := gin.CreateTestContext(nil)
	c.Set(jsplugin.ContextKeyPinnedPlugin, jsplugin.PinnedPlugin{
		Generation: registry.Generation(),
		Plugin:     plugin,
	})

	types, keys := pinnedTaskPluginIdentities(c, "generic-select")
	assert.Empty(t, types)
	assert.Equal(t, []string{"generic-select"}, keys)
}

func TestPinnedTaskPluginChannelTypesIncludesSharedEndpointProviders(t *testing.T) {
	registry := jsplugin.NewRegistry()
	_, err := registry.Register(channelSelectEndpointPluginSource("gemini-select", constant.ChannelTypeGemini), jsplugin.Options{})
	require.NoError(t, err)
	_, err = registry.Register(channelSelectEndpointPluginSource("vertex-select", constant.ChannelTypeVertexAi), jsplugin.Options{})
	require.NoError(t, err)
	candidates := registry.Generation().LookupEndpointCandidates("POST", "/v1/responses", "task-model")
	require.Len(t, candidates, 2)

	c, _ := gin.CreateTestContext(nil)
	c.Set(jsplugin.ContextKeyPinnedPlugin, jsplugin.PinnedPlugin{
		Generation: registry.Generation(),
		Plugin:     candidates[0].Plugin,
	})
	c.Set(jsplugin.ContextKeyPinnedEndpoint, jsplugin.PinnedEndpoint{
		Generation: registry.Generation(),
		Plugin:     candidates[0].Plugin,
		Protocol:   candidates[0].Protocol,
		Operation:  candidates[0].Operation,
		Model:      "task-model",
		Candidates: candidates,
	})

	AppendTaskPluginIdentityFilter(c, candidates[0].Plugin.Meta.Key)
	filters := GetChannelConstraints(c).Filters
	require.Len(t, filters, 1)
	assert.Equal(t, []int{constant.ChannelTypeGemini, constant.ChannelTypeVertexAi}, filters[0].TaskPluginChannelTypes)
	assert.Equal(t, []string{"gemini-select", "vertex-select"}, filters[0].TaskPluginKeys)
}

func channelSelectTaskPluginSource(key string, channelType int) string {
	return fmt.Sprintf(`
export const meta = {
  apiVersion: 1,
  key: %q,
  name: %q,
  version: "1.0.0",
  author: {name: "Test"},
  %s
  models: ["task-model"],
  fetchMode: "per_task",
};
export function buildSubmitRequest() { return {}; }
export function parseSubmitResponse() { return {taskId: "task"}; }
export function buildQueryRequest() { return {}; }
export function parseTaskResult() { return {status: "SUCCESS"}; }
`, key, key, channelSelectChannelTypesField(channelType))
}

func channelSelectEndpointPluginSource(key string, channelType int) string {
	return fmt.Sprintf(`
export const meta = {
  apiVersion: 1,
  key: %q,
  name: %q,
  version: "1.0.0",
  author: {name: "Test"},
  %s
  models: ["task-model"],
  fetchMode: "per_task",
  protocols: [{name: "openai_responses", supports: ["stream", "sync", "background"]}],
};
export function buildSubmitRequest() { return {}; }
export function parseSubmitResponse() { return {taskId: "task"}; }
export function buildQueryRequest() { return {}; }
export function parseTaskResult() { return {status: "SUCCESS"}; }
export const protocols = {openai_responses: {
  decodeRequest: function(ctx) { return {kind: "submit", model: "task-model", requestBody: ctx.body.value}; },
  renderEvents: function() { return {events: [], state: null, done: false}; },
  renderFinal: function() { return {output: []}; },
}};
`, key, key, channelSelectChannelTypesField(channelType))
}

func channelSelectChannelTypesField(channelType int) string {
	if channelType <= 0 || channelType == constant.ChannelTypeTaskPlugin {
		return ""
	}
	return fmt.Sprintf("channelTypes: [%d],", channelType)
}

func TestPinnedTaskPluginChannelTypesIncludesCompatibleTypes(t *testing.T) {
	registry := jsplugin.NewRegistry()
	plugin, err := registry.Register(channelSelectCompatiblePluginSource("sora-select", constant.ChannelTypeSora, constant.ChannelTypeOpenAI), jsplugin.Options{})
	require.NoError(t, err)

	c, _ := gin.CreateTestContext(nil)
	c.Set(jsplugin.ContextKeyPinnedPlugin, jsplugin.PinnedPlugin{
		Generation: registry.Generation(),
		Plugin:     plugin,
	})

	types, keys := pinnedTaskPluginIdentities(c, "sora-select")
	assert.Equal(t, []int{constant.ChannelTypeSora, constant.ChannelTypeOpenAI}, types)
	assert.Equal(t, []string{"sora-select"}, keys)
}

func channelSelectCompatiblePluginSource(key string, channelType, compatibleType int) string {
	return fmt.Sprintf(`
export const meta = {
  apiVersion: 1,
  key: %q,
  name: %q,
  version: "1.0.0",
  author: {name: "Test"},
  channelTypes: [%d, %d],
  models: ["task-model"],
  fetchMode: "per_task",
};
export function buildSubmitRequest() { return {}; }
export function parseSubmitResponse() { return {taskId: "task"}; }
export function buildQueryRequest() { return {}; }
export function parseTaskResult() { return {status: "SUCCESS"}; }
`, key, key, channelType, compatibleType)
}

func TestSharedType61IdentityFilterContainsAllCandidateKeys(t *testing.T) {
	registry := jsplugin.NewRegistry()
	for _, key := range []string{"alpha", "beta"} {
		_, err := registry.Register(channelSelectEndpointPluginSource(key, 0), jsplugin.Options{})
		require.NoError(t, err)
	}
	generation := registry.Generation()
	candidates := generation.LookupEndpointCandidates("POST", "/v1/responses", "task-model")
	require.Len(t, candidates, 2)
	c, _ := gin.CreateTestContext(nil)
	c.Set(jsplugin.ContextKeyPinnedEndpoint, jsplugin.PinnedEndpoint{Generation: generation, Plugin: candidates[0].Plugin, Candidates: candidates})
	AppendTaskPluginIdentityFilter(c, "alpha")
	filters := GetChannelConstraints(c).Filters
	require.Len(t, filters, 1)
	assert.Equal(t, "alpha", filters[0].TaskPluginKey)
	assert.Equal(t, []string{"alpha", "beta"}, filters[0].TaskPluginKeys)
	assert.Empty(t, filters[0].TaskPluginChannelTypes)
}
