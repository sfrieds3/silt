package doctor

import (
	"context"
	"database/sql"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/sfrieds3/silt/internal/ingest"
	"github.com/sfrieds3/silt/internal/store"
)

type fileKey struct {
	host, source, path string
}

func checkFiles(ctx context.Context, db *sql.DB, targets []ingest.Target) Check {
	keys, records, err := readFiles(ctx, db)
	if err != nil {
		return Check{"files", Fail, fmt.Sprintf("read file records: %v", err)}
	}
	var problems issues
	var commands int
	for _, t := range targets {
		if t.Source.Adapter == "command" {
			// The synthetic path isn't a disk file. Do not run the command to check freshness.
			delete(records, fileKey{t.Host, t.Source.Name, "command:" + t.Source.Name})
			commands++
			continue
		}
		if err := compareTarget(ctx, t, records, &problems); err != nil {
			return Check{"files", Fail, err.Error()}
		}
	}
	for _, k := range keys {
		if _, left := records[k]; !left {
			continue
		}
		switch _, err := os.Lstat(k.path); {
		case os.IsNotExist(err):
			problems.add("%s/%s: indexed path %q is missing", k.host, k.source, k.path)
		case err != nil:
			problems.add("%s/%s: %v", k.host, k.source, err)
		default:
			problems.add("%s/%s: indexed path %q was not selected by any enabled source", k.host, k.source, k.path)
		}
	}
	detail := "indexed files match disk"
	if commands > 0 {
		detail += fmt.Sprintf(" (%d command source(s) not run)", commands)
	}
	return problems.check("files", detail, "run `silt index` to refresh active sources; review `silt config show` for inactive sources")
}

func readFiles(ctx context.Context, db *sql.DB) ([]fileKey, map[fileKey]store.FileInfo, error) {
	rows, err := db.QueryContext(ctx, `SELECT host, source, path, size, mtime, offset, next_seq FROM files ORDER BY host, source, path`)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var keys []fileKey
	records := map[fileKey]store.FileInfo{}
	for rows.Next() {
		var k fileKey
		var f store.FileInfo
		if err := rows.Scan(&k.host, &k.source, &k.path, &f.Size, &f.Mtime, &f.Offset, &f.NextSeq); err != nil {
			return nil, nil, err
		}
		keys = append(keys, k)
		records[k] = f
	}
	return keys, records, rows.Err()
}

func compareTarget(ctx context.Context, t ingest.Target, records map[fileKey]store.FileInfo, problems *issues) error {
	root := filepath.Clean(t.Root)
	return filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			// Missing roots already belong to the config or mirror check.
			if p != root || !os.IsNotExist(err) {
				problems.add("%s/%s: %v", t.Host, t.Source.Name, err)
			}
			return nil
		}
		if p == root || d.IsDir() || !ingest.Matches(t.Source, root, p) {
			return nil
		}
		k := fileKey{t.Host, t.Source.Name, p}
		f, indexed := records[k]
		delete(records, k)
		info, err := d.Info()
		switch {
		case err != nil:
			problems.add("%s/%s: %v", k.host, k.source, err)
		case !indexed:
			problems.add("%s/%s: %q is not indexed", k.host, k.source, p)
		case f.Offset < 0 || f.Offset > f.Size || f.NextSeq < 0:
			problems.add("%s/%s: %q has invalid recorded offset or sequence; run `silt index --force`", k.host, k.source, p)
		case f.Size != info.Size() || f.Mtime != info.ModTime().UnixNano():
			problems.add("%s/%s: %q changed since indexing", k.host, k.source, p)
		}
		return nil
	})
}
