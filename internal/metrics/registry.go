package metrics

import (
	"io"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
)

type metricType string

const (
	TypeGauge   metricType = "gauge"
	TypeCounter metricType = "counter"
)

type metricFamily struct {
	name   string
	help   string
	mtype  metricType
	values map[string]sample
}

type sample struct {
	labels map[string]string
	value  float64
}

// Registry is a lightweight, zero-dependency, concurrency-safe Prometheus metrics registry.
type Registry struct {
	mu       sync.RWMutex
	families map[string]*metricFamily
}

// NewRegistry creates an empty Prometheus metrics registry.
func NewRegistry() *Registry {
	return &Registry{
		families: make(map[string]*metricFamily),
	}
}

func (r *Registry) ensureFamily(name, help string, mtype metricType) *metricFamily {
	fam, ok := r.families[name]
	if !ok {
		fam = &metricFamily{
			name:   name,
			help:   help,
			mtype:  mtype,
			values: make(map[string]sample),
		}
		r.families[name] = fam
	}
	return fam
}

// SetGauge sets the value of a labeled gauge metric.
func (r *Registry) SetGauge(name, help string, labels map[string]string, value float64) {
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return
	}
	key := labelKey(labels)
	r.mu.Lock()
	defer r.mu.Unlock()
	fam := r.ensureFamily(name, help, TypeGauge)
	fam.values[key] = sample{
		labels: cloneLabels(labels),
		value:  value,
	}
}

// IncCounter increments a labeled counter metric by delta (must be >= 0).
func (r *Registry) IncCounter(name, help string, labels map[string]string, delta float64) {
	if delta < 0 || math.IsNaN(delta) || math.IsInf(delta, 0) {
		return
	}
	key := labelKey(labels)
	r.mu.Lock()
	defer r.mu.Unlock()
	fam := r.ensureFamily(name, help, TypeCounter)
	cur := fam.values[key]
	cur.labels = cloneLabels(labels)
	cur.value += delta
	fam.values[key] = cur
}

// SetCounter sets an externally-tracked monotonically increasing counter metric.
func (r *Registry) SetCounter(name, help string, labels map[string]string, value float64) {
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return
	}
	key := labelKey(labels)
	r.mu.Lock()
	defer r.mu.Unlock()
	fam := r.ensureFamily(name, help, TypeCounter)
	fam.values[key] = sample{
		labels: cloneLabels(labels),
		value:  value,
	}
}

// DeleteByPrefix removes all samples in families matching a prefix (useful on config reload or GPU refresh).
func (r *Registry) DeleteByLabel(labelKeyName, labelValue string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, fam := range r.families {
		for k, s := range fam.values {
			if s.labels[labelKeyName] == labelValue {
				delete(fam.values, k)
			}
		}
	}
}

// ResetFamily clears all samples inside a specific metric family.
func (r *Registry) ResetFamily(name string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if fam, ok := r.families[name]; ok {
		fam.values = make(map[string]sample)
	}
}

// WritePrometheus writes all registered metrics in Prometheus text exposition format 0.0.4.
func (r *Registry) WritePrometheus(w io.Writer) error {
	r.mu.RLock()
	defer r.mu.RUnlock()

	names := make([]string, 0, len(r.families))
	for name := range r.families {
		names = append(names, name)
	}
	sort.Strings(names)

	var sb strings.Builder
	for _, name := range names {
		fam := r.families[name]
		if len(fam.values) == 0 {
			continue
		}
		sb.WriteString("# HELP ")
		sb.WriteString(fam.name)
		sb.WriteByte(' ')
		sb.WriteString(escapeHelp(fam.help))
		sb.WriteByte('\n')

		sb.WriteString("# TYPE ")
		sb.WriteString(fam.name)
		sb.WriteByte(' ')
		sb.WriteString(string(fam.mtype))
		sb.WriteByte('\n')

		keys := make([]string, 0, len(fam.values))
		for k := range fam.values {
			keys = append(keys, k)
		}
		sort.Strings(keys)

		for _, k := range keys {
			s := fam.values[k]
			sb.WriteString(fam.name)
			if len(s.labels) > 0 {
				sb.WriteByte('{')
				sb.WriteString(formatLabels(s.labels))
				sb.WriteByte('}')
			}
			sb.WriteByte(' ')
			sb.WriteString(strconv.FormatFloat(s.value, 'g', -1, 64))
			sb.WriteByte('\n')
		}
	}

	_, err := io.WriteString(w, sb.String())
	return err
}

// Handler returns an http.Handler serving /metrics in Prometheus exposition format.
func (r *Registry) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		_ = r.WritePrometheus(w)
	})
}

func cloneLabels(src map[string]string) map[string]string {
	if len(src) == 0 {
		return nil
	}
	dst := make(map[string]string, len(src))
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

func labelKey(labels map[string]string) string {
	if len(labels) == 0 {
		return ""
	}
	keys := make([]string, 0, len(labels))
	for k := range labels {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var sb strings.Builder
	for i, k := range keys {
		if i > 0 {
			sb.WriteByte(0)
		}
		sb.WriteString(k)
		sb.WriteByte('=')
		sb.WriteString(labels[k])
	}
	return sb.String()
}

func formatLabels(labels map[string]string) string {
	keys := make([]string, 0, len(labels))
	for k := range labels {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var sb strings.Builder
	for i, k := range keys {
		if i > 0 {
			sb.WriteByte(',')
		}
		sb.WriteString(k)
		sb.WriteString(`="`)
		sb.WriteString(escapeLabelValue(labels[k]))
		sb.WriteByte('"')
	}
	return sb.String()
}

func escapeHelp(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, "\n", `\n`)
	return s
}

func escapeLabelValue(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, "\n", `\n`)
	s = strings.ReplaceAll(s, `"`, `\"`)
	return s
}
