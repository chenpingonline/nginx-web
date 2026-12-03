package domain

import (
	"strings"
	"testing"
)

func TestValidateCustomConfigs(t *testing.T) {
	valid := []CustomConfig{{Name: "custom-1panel.conf", Content: "server { return 200; }"}, {Name: "dns.stream", Content: "server { listen 9000; }"}, {Name: "010-generated.conf", Content: "server {}"}, {Name: "custom-" + strings.Repeat("a", 72) + ".stream", Content: "# long legacy name"}}
	if err := ValidateCustomConfigs(valid); err != nil {
		t.Fatal(err)
	}
	for _, configs := range [][]CustomConfig{
		{{Name: "../site.conf", Content: "server {}"}},
		{{Name: "dir/site.conf", Content: "server {}"}},
		{{Name: "site.conf.bak", Content: "server {}"}},
		{{Name: ".hidden.conf", Content: "server {}"}},
		{{Name: strings.Repeat("a", 80) + ".stream", Content: "server {}"}},
		{{Name: "custom-empty.conf", Content: "  "}},
		{{Name: "custom-a.conf", Content: "x"}, {Name: "CUSTOM-A.conf", Content: "y"}},
	} {
		if err := ValidateCustomConfigs(configs); err == nil {
			t.Fatal("accepted invalid custom config", configs)
		}
	}
}
