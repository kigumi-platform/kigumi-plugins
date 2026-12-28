package main

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/parquet-go/parquet-go"
	"github.com/parquet-go/parquet-go/compress/zstd"

	specaudit "kigumi.sadman.xyz/kigumi/spec/audit"

	"kigumi.sadman.xyz/kigumi-plugins/sdk/go/buildinfo"
)

// ocsfGroup is the events of one OCSF class and one day (UTC) of a batch:
// one Parquet object, as data lakes such as Security Lake take them.
type ocsfGroup struct {
	class specaudit.OCSFClassInfo
	day   string // YYYYMMDD
	rows  []ocsfRow
}

type ocsfRow struct {
	time int64 // OCSF time, ms
	ocsf []byte
	raw  []byte // the event as core wrote it
}

// groupOCSF splits events, as core wrote them, by OCSF class and day, each
// group sorted by time.
func groupOCSF(events []json.RawMessage) ([]*ocsfGroup, error) {
	classes := map[int]specaudit.OCSFClassInfo{}
	for _, c := range specaudit.OCSFClasses() {
		classes[c.UID] = c
	}
	byKey := map[string]*ocsfGroup{}
	var out []*ocsfGroup
	for i, raw := range events {
		o, err := specaudit.ToOCSF(raw)
		if err != nil {
			return nil, fmt.Errorf("events[%d]: %w", i, err)
		}
		var head struct {
			ClassUID int   `json:"class_uid"`
			Time     int64 `json:"time"`
		}
		json.Unmarshal(o, &head)
		day := time.UnixMilli(head.Time).UTC().Format("20060102")
		key := fmt.Sprint(head.ClassUID, "/", day)
		g := byKey[key]
		if g == nil {
			g = &ocsfGroup{class: classes[head.ClassUID], day: day}
			byKey[key] = g
			out = append(out, g)
		}
		g.rows = append(g.rows, ocsfRow{time: head.Time, ocsf: o, raw: raw})
	}
	for _, g := range out {
		slices.SortStableFunc(g.rows, func(a, b ocsfRow) int { return cmp.Compare(a.time, b.time) })
	}
	return out, nil
}

// ocsfSchema is the Parquet schema of an OCSF class: its columns, each
// optional unless every event has it.
func ocsfSchema(uid int) *parquet.Schema {
	return parquet.NewSchema("ocsf", columnsGroup(specaudit.OCSFColumns(uid)))
}

func columnsGroup(cols []specaudit.OCSFColumn) parquet.Group {
	g := parquet.Group{}
	for _, c := range cols {
		var n parquet.Node
		switch c.Type {
		case "string":
			n = parquet.String()
		case "integer":
			n = parquet.Int(32)
		case "long":
			n = parquet.Int(64)
		case "object":
			n = columnsGroup(c.Columns)
		case "map":
			n = parquet.Map(parquet.String(), parquet.String())
		}
		if c.List {
			n = parquet.List(n)
		}
		if !c.Required {
			n = parquet.Optional(n)
		}
		g[c.Name] = n
	}
	return g
}

// row is an OCSF event as a Parquet row of cols: numbers as the column's
// integers, unmapped as a map of strings, kigumi the event as core wrote
// it.
func row(r ocsfRow, cols []specaudit.OCSFColumn) (map[string]any, error) {
	dec := json.NewDecoder(bytes.NewReader(r.ocsf))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil {
		return nil, err
	}
	out, err := rowOf(m, cols)
	if err != nil {
		return nil, err
	}
	out["unmapped"] = map[string]string{"kigumi": string(r.raw)}
	return out, nil
}

func rowOf(m map[string]any, cols []specaudit.OCSFColumn) (map[string]any, error) {
	out := map[string]any{}
	for _, c := range cols {
		v, ok := m[c.Name]
		if !ok || c.Type == "map" {
			continue
		}
		conv := func(v any) (any, error) { return value(v, c) }
		if !c.List {
			x, err := conv(v)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", c.Name, err)
			}
			out[c.Name] = x
			continue
		}
		arr, _ := v.([]any)
		list := make([]any, len(arr))
		for i, e := range arr {
			x, err := conv(e)
			if err != nil {
				return nil, fmt.Errorf("%s[%d]: %w", c.Name, i, err)
			}
			list[i] = x
		}
		out[c.Name] = list
	}
	return out, nil
}

func value(v any, c specaudit.OCSFColumn) (any, error) {
	switch c.Type {
	case "string":
		if s, ok := v.(string); ok {
			return s, nil
		}
	case "integer", "long":
		n, ok := v.(json.Number)
		if !ok {
			break
		}
		i, err := n.Int64()
		if err != nil {
			return nil, err
		}
		if c.Type == "integer" {
			return int32(i), nil
		}
		return i, nil
	case "object":
		if o, ok := v.(map[string]any); ok {
			return rowOf(o, c.Columns)
		}
	}
	return nil, fmt.Errorf("%v is not a %s", v, c.Type)
}

// encodeParquet writes g as one Parquet object: zstd, pages of at most
// 1 MB, one row group (a batch is at most 1000 events).
func encodeParquet(g *ocsfGroup) ([]byte, error) {
	cols := specaudit.OCSFColumns(g.class.UID)
	var buf bytes.Buffer
	w := parquet.NewWriter(&buf, ocsfSchema(g.class.UID), parquet.Compression(&zstd.Codec{}), parquet.PageBufferSize(1<<20),
		parquet.CreatedBy("kigumi audit-sink-s3", buildinfo.Version(), ""))
	for _, r := range g.rows {
		m, err := row(r, cols)
		if err != nil {
			return nil, fmt.Errorf("event %s: %w", r.raw, err)
		}
		if err := w.Write(m); err != nil {
			return nil, err
		}
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
