package server

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/MinhQuang02/kube-agent-platform/internal/traces"
)

// describingRegisterer records the names of the metrics registered with it.
type describingRegisterer struct{ names map[string]bool }

var fqName = regexp.MustCompile(`fqName: "([^"]+)"`)

func (d describingRegisterer) Register(c prometheus.Collector) error {
	ch := make(chan *prometheus.Desc)
	go func() {
		c.Describe(ch)
		close(ch)
	}()
	for desc := range ch {
		if m := fqName.FindStringSubmatch(desc.String()); m != nil {
			d.names[m[1]] = true
		}
	}
	return nil
}

func (d describingRegisterer) MustRegister(cs ...prometheus.Collector) {
	for _, c := range cs {
		_ = d.Register(c)
	}
}

func (describingRegisterer) Unregister(prometheus.Collector) bool { return true }

// platformSeries returns the metrics and recording rules the platform
// provides.
func platformSeries(t *testing.T) map[string]bool {
	t.Helper()
	reg := describingRegisterer{names: map[string]bool{}}
	NewMetrics(reg)
	newRequestMetrics(reg)
	(&BudgetStatus{}).RegisterMetrics(reg)
	(&RuntimeEventsHandler{}).RegisterMetrics(reg)
	(&Approvals{}).RegisterMetrics(reg)
	(&AnomalyDetector{}).RegisterMetrics(reg)
	traces.New(nil, traces.Options{Metrics: reg})
	// The sidecar writes its metrics without a registry.
	source, err := os.ReadFile("../sidecar/metrics.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range regexp.MustCompile(`metric\(w, "([^"]+)"`).FindAllStringSubmatch(string(source), -1) {
		reg.names[m[1]] = true
	}
	record := regexp.MustCompile(`record: (\S+)`)
	for _, f := range []string{"../../config/prometheus/rules.yaml", "../controller/testdata/slo-rules.yaml"} {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range record.FindAllStringSubmatch(string(data), -1) {
			reg.names[m[1]] = true
		}
	}
	return reg.names
}

type dashboardPanel struct {
	Type       string `json:"type"`
	Title      string `json:"title"`
	Datasource *struct {
		UID string `json:"uid"`
	} `json:"datasource"`
	GridPos struct{ H, W, X, Y int } `json:"gridPos"`
	Targets []struct {
		Expr string `json:"expr"`
	} `json:"targets"`
}

type dashboardFile struct {
	UID        string           `json:"uid"`
	Title      string           `json:"title"`
	Tags       []string         `json:"tags"`
	Panels     []dashboardPanel `json:"panels"`
	Templating struct {
		List []struct {
			Name string `json:"name"`
		} `json:"list"`
	} `json:"templating"`
}

var (
	platformMetric = regexp.MustCompile(`\bkap[_:][A-Za-z0-9_:]+`)
	variable       = regexp.MustCompile(`\$\{?([A-Za-z_][A-Za-z0-9_]*)`)
	histogramPart  = regexp.MustCompile(`_(bucket|sum|count)$`)
)

func TestDashboards(t *testing.T) {
	files, err := filepath.Glob("../../config/grafana/dashboards/*.json")
	if err != nil || len(files) == 0 {
		t.Fatalf("no dashboards: %v", err)
	}
	series := platformSeries(t)
	uids := map[string]bool{}
	for _, f := range files {
		t.Run(filepath.Base(f), func(t *testing.T) {
			data, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			var d dashboardFile
			if err := json.Unmarshal(data, &d); err != nil {
				t.Fatal(err)
			}
			if !strings.HasPrefix(d.UID, "kap-") || uids[d.UID] || !strings.HasPrefix(d.Title, "KAP / ") || len(d.Tags) == 0 {
				t.Errorf("uid %q, title %q, tags %v", d.UID, d.Title, d.Tags)
			}
			uids[d.UID] = true
			vars := map[string]bool{"__rate_interval": true, "__range": true}
			for _, v := range d.Templating.List {
				vars[v.Name] = true
			}
			if !vars["datasource"] {
				t.Error("no datasource variable")
			}
			checkLayout(t, d.Panels)
			for _, p := range d.Panels {
				if p.Type == "row" {
					continue
				}
				if p.Datasource == nil || p.Datasource.UID != "${datasource}" || len(p.Targets) == 0 {
					t.Errorf("panel %q: datasource %+v, %d targets", p.Title, p.Datasource, len(p.Targets))
				}
				for _, target := range p.Targets {
					for _, name := range platformMetric.FindAllString(target.Expr, -1) {
						if !series[histogramPart.ReplaceAllString(name, "")] && !series[name] {
							t.Errorf("panel %q queries %s, which the platform does not provide", p.Title, name)
						}
					}
					for _, m := range variable.FindAllStringSubmatch(target.Expr, -1) {
						if !vars[m[1]] {
							t.Errorf("panel %q uses the undefined variable %s", p.Title, m[1])
						}
					}
				}
			}
		})
	}
}

// checkLayout verifies that panels fit the 24 column grid without
// overlapping.
func checkLayout(t *testing.T, panels []dashboardPanel) {
	t.Helper()
	taken := map[[2]int]string{}
	for _, p := range panels {
		g := p.GridPos
		if g.W <= 0 || g.H <= 0 || g.X < 0 || g.X+g.W > 24 {
			t.Errorf("panel %q is outside the grid: %+v", p.Title, g)
		}
		for x := g.X; x < g.X+g.W; x++ {
			for y := g.Y; y < g.Y+g.H; y++ {
				if other, ok := taken[[2]int{x, y}]; ok {
					t.Errorf("panels %q and %q overlap", other, p.Title)
					return
				}
				taken[[2]int{x, y}] = p.Title
			}
		}
	}
}
