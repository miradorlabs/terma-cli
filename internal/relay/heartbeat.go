package relay

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"

	"github.com/miradorlabs/terma-cli/internal/machine"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

const (
	HeartbeatService      = "terma-relay"
	DefaultHeartbeatEvery = 15 * time.Minute
)

var errNoHeartbeat = errors.New("this relay sends no heartbeat")

func (r *Relay) heartbeat(ctx context.Context, reason, exit string) error {
	if r.opts.HeartbeatSend == nil {
		return errNoHeartbeat
	}
	if r.opts.HookLosses != nil {
		r.hookLossesMu.Lock()
		for reason, n := range r.opts.HookLosses() {
			r.stats.dropped(hooksSignal, reason, n)
		}
		r.hookLossesMu.Unlock()
	}
	delta := r.stats.takeSinceBeat()
	var attrs []*commonpb.KeyValue
	if exit != "" {
		attrs = append(attrs, &commonpb.KeyValue{Key: semconv.TermaRelayExitReasonKey, Value: strValue(exit)})
	}
	unclassified := 0
	for _, name := range slices.Sorted(maps.Keys(delta)) {
		if strings.HasPrefix(name, unclassifiedPrefix) {
			unclassified += delta[name]
			continue
		}
		attrs = append(attrs, counterAttr(name, delta[name]))
	}
	if unclassified != 0 {
		attrs = append(attrs, counterAttr(unclassifiedPrefix, unclassified))
	}
	if err := r.opts.HeartbeatSend(ctx, r.heartbeatData(reason, attrs)); err != nil {
		r.stats.untake(delta)
		r.stats.add("heartbeats_failed", 1)
		r.warnf("heartbeat: %v", err)
		return err
	}
	r.stats.add("heartbeats_sent", 1)
	return nil
}

const hooksSignal Signal = "hooks"

const unclassifiedPrefix = "unclassified"

func counterAttr(name string, n int) *commonpb.KeyValue {
	return &commonpb.KeyValue{Key: semconv.TermaRelayHeartbeatCounterKey + "." + name,
		Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: int64(n)}}}
}

func (r *Relay) StopHeartbeat(ctx context.Context, exit string) error {
	return r.heartbeat(ctx, semconv.TermaRelayHeartbeatReasonExit, exit)
}

func NameHeartbeatUser(beat *logspb.LogsData, user string) {
	if user == "" {
		return
	}
	for _, rl := range beat.GetResourceLogs() {
		for _, sl := range rl.GetScopeLogs() {
			for _, rec := range sl.GetLogRecords() {
				rec.Attributes = append(rec.Attributes, &commonpb.KeyValue{Key: semconv.TermaUserIDKey, Value: strValue(user)})
			}
		}
	}
}

func (r *Relay) heartbeatData(reason string, attrs []*commonpb.KeyValue) *logspb.LogsData {
	host := machine.Name()
	now := uint64(r.opts.Now().UnixNano())
	rec := &logspb.LogRecord{
		TimeUnixNano: now, ObservedTimeUnixNano: now,
		SeverityNumber: logspb.SeverityNumber_SEVERITY_NUMBER_INFO, SeverityText: "INFO",
		EventName: semconv.TermaRelayHeartbeatEvent,
		Body:      strValue(semconv.TermaRelayHeartbeatEvent),
		Attributes: append([]*commonpb.KeyValue{
			{Key: semconv.TermaRelayHeartbeatReasonKey, Value: strValue(reason)},
			{Key: semconv.HostNameKey, Value: strValue(host)},
		}, attrs...),
	}
	if r.opts.UpdateAuto != nil {
		if auto := r.opts.UpdateAuto(); auto != "" {
			rec.Attributes = append(rec.Attributes, &commonpb.KeyValue{Key: semconv.TermaUpdateAutoKey, Value: strValue(auto)})
		}
	}
	res := &resourcepb.Resource{Attributes: []*commonpb.KeyValue{
		{Key: semconv.ServiceNameKey, Value: strValue(HeartbeatService)},
		{Key: semconv.ServiceVersionKey, Value: strValue(r.opts.Version)},
		{Key: semconv.HostNameKey, Value: strValue(host)},
		{Key: semconv.TermaSchemaVersionKey, Value: strValue(semconv.SchemaVersion)},
	}}
	if r.opts.Launch != "" {
		res.Attributes = append(res.Attributes, &commonpb.KeyValue{Key: semconv.TermaRelayLaunchKey, Value: strValue(r.opts.Launch)})
	}
	if r.opts.InstallMethod != "" {
		res.Attributes = append(res.Attributes, &commonpb.KeyValue{Key: semconv.TermaInstallMethodKey, Value: strValue(r.opts.InstallMethod)})
	}
	if r.opts.Installation != nil {
		if id := r.opts.Installation(); id != "" {
			res.Attributes = append(res.Attributes, &commonpb.KeyValue{Key: semconv.TermaInstallationIDKey, Value: strValue(id)})
		}
	}
	return &logspb.LogsData{ResourceLogs: []*logspb.ResourceLogs{{Resource: res,
		ScopeLogs: []*logspb.ScopeLogs{{Scope: &commonpb.InstrumentationScope{Name: HeartbeatService, Version: r.opts.Version}, LogRecords: []*logspb.LogRecord{rec}}}}}}
}
