// Command collector-registry computes a dry-run registry from a stream of
// target/site rows. It has no database credentials or network dependencies.
// Only -export emits source metadata. Pipe it directly to the scoped importer.
package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/ai-employee-platform/server/internal/collector"
)

func main() {
	emit := flag.Bool("export", false, "emit base64 source JSON instead of counts")
	flag.Parse()
	ctx := context.Background()
	st := collector.NewMemoryStore()
	s := collector.NewService(st, nil)
	s.PublicSources = true
	d := json.NewDecoder(os.Stdin)
	for {
		var in struct {
			Target collector.Target
			Site   string
		}
		if err := d.Decode(&in); err == io.EOF {
			break
		} else if err != nil {
			panic("invalid target stream")
		}
		t := in.Target
		if t.ID == "" || t.OwnerID == "" || t.OwnerID == "*" {
			panic("invalid target owner or id")
		}
		body, _ := json.Marshal(t)
		rows := []collector.Record{{Owner: t.OwnerID, Kind: "target", ID: t.ID, Body: body}}
		if err := st.Commit(ctx, rows); err != nil {
			panic(err)
		}
	}
	if err := s.SyncPublicSources(ctx); err != nil {
		panic(err)
	}
	views, err := s.Sources(ctx, "", true)
	if err != nil {
		panic(err)
	}
	counts := map[string]int{}
	sources := []collector.PublicSource{}
	for _, v := range views {
		counts[v.Source+"_sources"]++
		counts[v.Source+"_members"] += v.Subscribers
		if v.Subscribers > 0 {
			counts[v.Source+"_active"]++
		}
		sources = append(sources, v.PublicSource)
	}
	if *emit {
		b, err := json.Marshal(sources)
		if err != nil {
			panic(err)
		}
		fmt.Println(base64.StdEncoding.EncodeToString(b))
		return
	}
	if err := json.NewEncoder(os.Stdout).Encode(counts); err != nil {
		panic(err)
	}
}
