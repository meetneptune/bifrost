package server

import (
	"context"
	"testing"

	"github.com/maximhq/bifrost/core/schemas"
	"github.com/maximhq/bifrost/framework/logstore"
	"github.com/maximhq/bifrost/plugins/logging"
	"github.com/maximhq/bifrost/transports/v2/bifrost-http/lib"
)

// TestLoggingPluginConfigTakesCaptureClientIPFromLogsStore pins that every load of the logging plugin, a reload from the
// stored plugin config included, follows logs_store.capture_client_ip rather than whatever the plugin config carries.
func TestLoggingPluginConfigTakesCaptureClientIPFromLogsStore(t *testing.T) {
	for _, capture := range []bool{true, false} {
		bifrostConfig := &lib.Config{LogsStoreConfig: &logstore.Config{CaptureClientIP: capture}}
		// A stored plugin config, as a PUT /api/plugins/logging reload decodes it: no capture_client_ip, or a stale one.
		for _, stored := range []map[string]any{{}, {"capture_client_ip": !capture}} {
			got, err := loggingPluginConfig(stored, bifrostConfig)
			if err != nil {
				t.Fatalf("loggingPluginConfig(%v): %v", stored, err)
			}
			if got.CaptureClientIP != capture {
				t.Errorf("logs_store capture=%t, stored %v: CaptureClientIP = %t, want %t", capture, stored, got.CaptureClientIP, capture)
			}
		}
	}
	got, err := loggingPluginConfig(map[string]any{"capture_client_ip": true}, &lib.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if got.CaptureClientIP {
		t.Error("without a logs_store config, capture stays off")
	}
}

// TestDroppedLogRowsFollowsTheLoadedLoggingPlugin pins the source bifrost.logs.dropped reads:
// nothing without a logging plugin, and the loaded plugin's total once one is registered,
// looked up at each read so a reloaded plugin is the one counted.
func TestDroppedLogRowsFollowsTheLoadedLoggingPlugin(t *testing.T) {
	bifrostConfig := &lib.Config{}
	source := droppedLogRows(bifrostConfig)
	if n, _, ok := source(context.Background()); ok {
		t.Fatalf("source = (%d, true) with no plugins, want absent", n)
	}
	others := []schemas.BasePlugin{removableGovernancePlugin{}}
	bifrostConfig.BasePlugins.Store(&others)
	if n, _, ok := source(context.Background()); ok {
		t.Fatalf("source = (%d, true) without a logging plugin, want absent", n)
	}
	loggingPlugin := &logging.LoggerPlugin{}
	withLogging := []schemas.BasePlugin{removableGovernancePlugin{}, loggingPlugin}
	bifrostConfig.BasePlugins.Store(&withLogging)
	if n, instance, ok := source(context.Background()); !ok || n != 0 || instance != any(loggingPlugin) {
		t.Fatalf("source = (%d, %v, %v), want the logging plugin's total and instance (0, %p, true)", n, instance, ok, loggingPlugin)
	}
}
