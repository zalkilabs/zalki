package config

import (
	"strconv"
	"time"

	"github.com/zalkilabs/zalki/internal/model"
)

// A bounded setting always limits something: it has a smallest and a largest value and no "off".
type boundedInt struct {
	key                         string
	fallback, smallest, largest int
	target                      *Value[int]
}

type boundedTime struct {
	key                         string
	fallback, smallest, largest time.Duration
	target                      *Value[time.Duration]
}

func resolveBoundedSettings(content fileContent, file map[string]string, result *Settings) error {
	for _, setting := range []boundedInt{
		{"antigravity.wakes_per_hour", 20, 1, 1000, &result.AntigravityWakesPerHour},
		{"logging.max_file_bytes", 5 << 20, 64 << 10, 50 << 20, &result.LogMaxFileBytes},
		{"logging.old_files", 3, 1, 10, &result.LogOldFiles},
		{"sends.per_pair_per_hour", model.DefaultFloodPairPerHour, 1, model.MaxFloodPairPerHour, &result.SendsPerPair},
		{"sends.per_receiver_per_hour", model.DefaultFloodInboundPerHour, 1, model.MaxFloodInboundPerHour, &result.SendsPerReceiver},
	} {
		raw := fileValue(content, file, setting.key, strconv.Itoa(setting.fallback))
		value, err := strconv.Atoi(raw.Value)
		if err != nil || value < setting.smallest || value > setting.largest {
			return settingError(content, setting.key, raw, "limit is out of range", "Set "+setting.key+" to an integer from "+strconv.Itoa(setting.smallest)+" through "+strconv.Itoa(setting.largest))
		}
		*setting.target = Value[int]{Value: value, Source: raw.Source, Origin: raw.Origin}
	}
	for _, setting := range []boundedTime{
		{"antigravity.helper_start_wait", 20 * time.Second, time.Second, 10 * time.Minute, &result.AntigravityHelperStartWait},
		{"plugins.install_timeout", 10 * time.Minute, time.Minute, time.Hour, &result.PluginInstallTimeout},
		{"watches.expire_after", 12 * time.Hour, time.Minute, 168 * time.Hour, &result.WatchExpireAfter},
	} {
		raw := fileValue(content, file, setting.key, setting.fallback.String())
		value, err := time.ParseDuration(raw.Value)
		if err != nil || value < setting.smallest || value > setting.largest {
			return settingError(content, setting.key, raw, "time is out of range", "Set "+setting.key+" to a Go duration from "+setting.smallest.String()+" through "+setting.largest.String())
		}
		*setting.target = Value[time.Duration]{Value: value, Source: raw.Source, Origin: raw.Origin}
	}
	feedWrite := fileValue(content, file, "plugins.feed_write_timeout", "1s")
	feedDuration, err := time.ParseDuration(feedWrite.Value)
	if err != nil || feedDuration <= 0 {
		return settingError(content, "plugins.feed_write_timeout", feedWrite, "invalid time", "Use a positive Go duration such as 1s")
	}
	result.FeedWriteTimeout = Value[time.Duration]{Value: feedDuration, Source: feedWrite.Source, Origin: feedWrite.Origin}
	return nil
}
