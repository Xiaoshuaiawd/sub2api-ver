package config

import (
	"github.com/spf13/viper"
	"strings"
	"testing"
)

func TestMetricsDefaultsAndEnvironment(t *testing.T) {
	viper.Reset()
	defer viper.Reset()
	setDefaults()
	viper.SetEnvKeyReplacer(strings.NewReplacer(".", "_"))
	viper.AutomaticEnv()
	var c Config
	if err := viper.Unmarshal(&c); err != nil {
		t.Fatal(err)
	}
	if c.Metrics.Enabled || c.Metrics.ListenAddress != "127.0.0.1:9091" || c.Metrics.SampleIntervalSeconds != 5 || c.Metrics.ClusterIntervalSeconds != 30 || !c.Metrics.RedisRequired || !c.Metrics.ClusterSnapshotsEnabled {
		t.Fatalf("unexpected defaults: %+v", c.Metrics)
	}
	t.Setenv("METRICS_ENABLED", "true")
	t.Setenv("METRICS_LISTEN_ADDRESS", "0.0.0.0:9091")
	t.Setenv("METRICS_REDIS_REQUIRED", "false")
	t.Setenv("METRICS_SAMPLE_INTERVAL_SECONDS", "10")
	if err := viper.Unmarshal(&c); err != nil {
		t.Fatal(err)
	}
	if !c.Metrics.Enabled || c.Metrics.RedisRequired || c.Metrics.ListenAddress != "0.0.0.0:9091" || c.Metrics.SampleIntervalSeconds != 10 {
		t.Fatalf("env unreachable: %+v", c.Metrics)
	}
}
