// Command evidence manages the Factuality Slice's evidence index: the CLI submit
// path for reference corpora and for user/admin ontology documents (plan D3).
//
//	evidence submit -tier reference -jsonl wiki.jsonl -license CC-BY-SA-4.0
//	evidence submit -tier user -tenant acme -dir ./domain-docs -license internal
//	evidence status
//	evidence search -q "The Eiffel Tower is 330 metres tall." [-tenant acme]
//	evidence verify
//	evidence ontology -file acme-config.json
//
// The index is the one the models daemon serves (KNIRV_EVIDENCE_DIR, else
// <app data>/knirvmodels/data/evidence). While a daemon is reachable, status, search,
// verify, submit and ontology go through it. Without one, the directory is opened here:
// writes take its writer lock, and reads open read-only if another process is writing.
// Quarantine is never written from here: it is the tier for live-web write-through only.
package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"knirvmodels/internal/cli/embedded"
	"knirvmodels/pkg/evidence"
	"knirvmodels/pkg/orgontology"
)

// ingestBatchBytes caps one submit batch by its JSON size. The daemon's ingest route refuses
// bodies over 64 MiB (models.maxIngestBody), so a batch of large documents is cut here
// before it reaches that limit. A single document is at most evidence.MaxDocBytes.
const ingestBatchBytes = 32 << 20

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "submit":
		err = cmdSubmit(os.Args[2:])
	case "status":
		err = cmdStatus(os.Args[2:])
	case "search":
		err = cmdSearch(os.Args[2:])
	case "verify":
		err = cmdVerify(os.Args[2:])
	case "ontology":
		err = cmdOntology(os.Args[2:])
	default:
		usage()
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "evidence:", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprint(os.Stderr, `evidence: the evidence index
  submit  -tier reference|user [-tenant T] (-dir D | -jsonl F) [-license L] [-batch N] [-socket S]
  status  [-socket S]
  search  -q TEXT [-subject S -property P] [-tenant T] [-k N] [-socket S]
  verify  [-socket S]            re-hash every stored snapshot
  ontology -file CONFIG.json [-socket S]  load an organization's onboarding ontology (the ontology tier)
  ontology -remove ORG [-socket S]        retire an organization's ontology
common flag: -index DIR (default: the daemon's index; not allowed while a daemon runs)
`)
}

func defaultDir() string {
	if v := strings.TrimSpace(os.Getenv("KNIRV_EVIDENCE_DIR")); v != "" {
		return v
	}
	if d, err := embedded.GetAppDataDir(); err == nil {
		return filepath.Join(d, "knirvmodels", "data", "evidence")
	}
	return filepath.Join(os.TempDir(), "knirvmodels", "data", "evidence")
}

// docJSONSize is the byte length of d as it is sent in a batch.
func docJSONSize(d evidence.Doc) (int, error) {
	b, err := json.Marshal(d)
	return len(b), err
}

func cmdSubmit(args []string) error {
	fs := flag.NewFlagSet("submit", flag.ExitOnError)
	dir := fs.String("index", defaultDir(), "index directory")
	tier := fs.String("tier", "", "reference or user")
	tenant := fs.String("tenant", "", "tenant that owns user-tier documents")
	src := fs.String("dir", "", "directory of .txt / .md files (recursive)")
	jsonl := fs.String("jsonl", "", "JSONL file, one document per line")
	license := fs.String("license", "", "license recorded with every document")
	urlPrefix := fs.String("url-prefix", "", "for -dir: prefix joined with the relative path as the document URL")
	textF := fs.String("text-field", "text", "JSONL field holding the text")
	idF := fs.String("id-field", "id", "JSONL field holding the id")
	titleF := fs.String("title-field", "title", "JSONL field holding the title")
	urlF := fs.String("url-field", "url", "JSONL field holding the URL")
	batch := fs.Int("batch", 500, "documents per ingest batch (each batch is one segment before compaction; also cut at 32 MiB of JSON)")
	socket := fs.String("socket", "", "models daemon socket (default $KNIRV_MODELS_SOCKET or "+defaultDaemonSocket+")")
	fs.Parse(args)
	t := evidence.Tier(*tier)
	switch t {
	case evidence.TierReference:
	case evidence.TierUser:
		if strings.TrimSpace(*tenant) == "" {
			return fmt.Errorf("-tenant is required for user-tier documents")
		}
	case evidence.TierQuarantine:
		return fmt.Errorf("quarantine is written only by live-web write-through, not from the CLI")
	default:
		return fmt.Errorf("-tier must be reference or user")
	}
	if (*src == "") == (*jsonl == "") {
		return fmt.Errorf("give exactly one of -dir and -jsonl")
	}
	// A running daemon owns the index: the batch goes through it. Without one, the CLI
	// writes the directory itself, under the directory's writer lock.
	sock := daemonSocket(*socket)
	up, err := daemonRunning(sock)
	if err != nil {
		return err
	}
	var ingest func(evidence.Batch) (evidence.BatchResult, error)
	var version func() (string, error)
	if up {
		if flagSet(fs, "index") {
			return refuseIndexFlagWithDaemon(sock)
		}
		c := newDaemonClient(sock)
		ingest = func(b evidence.Batch) (evidence.BatchResult, error) { return ingestThroughDaemon(c, b) }
		version = func() (string, error) { return indexVersionFromDaemon(c) }
	} else {
		ix, err := evidence.OpenWritable(*dir, "")
		if err != nil {
			return err
		}
		defer ix.Close()
		ingest = ix.Ingest
		version = func() (string, error) { return ix.Version(), nil }
	}

	var pending []evidence.Doc
	pendingBytes := 0
	total, skipped, spans := 0, 0, 0
	flush := func() error {
		if len(pending) == 0 {
			return nil
		}
		r, err := ingest(evidence.Batch{Tier: t, Tenant: *tenant, Docs: pending})
		if err != nil {
			return err
		}
		total += r.Docs
		skipped += r.Skipped
		spans += r.Spans
		fmt.Fprintf(os.Stderr, "\r%d documents, %d passages", total, spans)
		pending = pending[:0]
		pendingBytes = 0
		return nil
	}
	add := func(d evidence.Doc) error {
		size, err := docJSONSize(d)
		if err != nil {
			return err
		}
		if len(pending) > 0 && pendingBytes+size > ingestBatchBytes {
			if err := flush(); err != nil {
				return err
			}
		}
		pending = append(pending, d)
		pendingBytes += size
		if len(pending) >= *batch {
			return flush()
		}
		return nil
	}
	if *src != "" {
		err = walkText(*src, *license, *urlPrefix, add)
	} else {
		err = readJSONL(*jsonl, *license, *idF, *titleF, *urlF, *textF, add)
	}
	if err == nil {
		err = flush()
	}
	fmt.Fprintln(os.Stderr)
	if err != nil {
		return err
	}
	ver, err := version()
	if err != nil {
		return err
	}
	fmt.Printf("ingested %d documents (%d passages); %d already present\nindex version %s\n", total, spans, skipped, ver)
	return nil
}

func walkText(root, license, urlPrefix string, add func(evidence.Doc) error) error {
	return filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		ext := strings.ToLower(filepath.Ext(p))
		if ext != ".txt" && ext != ".md" {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		doc := evidence.Doc{ID: rel, Title: strings.TrimSuffix(filepath.Base(p), ext), Text: string(b), License: license}
		if urlPrefix != "" {
			doc.URL = strings.TrimRight(urlPrefix, "/") + "/" + filepath.ToSlash(rel)
		}
		return add(doc)
	})
}

func readJSONL(path, license, idF, titleF, urlF, textF string, add func(evidence.Doc) error) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	n := 0
	for sc.Scan() {
		n++
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			return fmt.Errorf("line %d: %w", n, err)
		}
		str := func(k string) string {
			switch v := m[k].(type) {
			case string:
				return v
			case float64:
				return fmt.Sprint(int64(v))
			}
			return ""
		}
		doc := evidence.Doc{ID: str(idF), Title: str(titleF), URL: str(urlF), Text: str(textF), License: license}
		if v := str("license"); v != "" && license == "" {
			doc.License = v
		}
		if fs, ok := m["facts"].([]any); ok { // optional structured facts on the line
			for _, x := range fs {
				if fm, ok := x.(map[string]any); ok {
					doc.Facts = append(doc.Facts, evidence.Fact{Subject: fmt.Sprint(fm["subject"]), Property: fmt.Sprint(fm["property"]), Value: fmt.Sprint(fm["value"])})
				}
			}
		}
		if err := add(doc); err != nil {
			return err
		}
	}
	return sc.Err()
}

// open opens an index directory for reading. It is read-only while another process holds
// the directory's writer lock.
func open(dir string) (*evidence.Index, error) { return evidence.Open(dir, "") }

func cmdStatus(args []string) error {
	fs := flag.NewFlagSet("status", flag.ExitOnError)
	dir := fs.String("index", defaultDir(), "index directory")
	socket := fs.String("socket", "", "models daemon socket (default $KNIRV_MODELS_SOCKET or "+defaultDaemonSocket+")")
	fs.Parse(args)
	sock := daemonSocket(*socket)
	up, err := daemonRunning(sock)
	if err != nil {
		return err
	}
	if up {
		if flagSet(fs, "index") {
			return refuseIndexFlagWithDaemon(sock)
		}
		data, err := statusThroughDaemon(newDaemonClient(sock))
		if err != nil {
			return err
		}
		return printJSON(data)
	}
	ix, err := open(*dir)
	if err != nil {
		return err
	}
	defer ix.Close()
	b, _ := json.MarshalIndent(ix.Status(), "", "  ")
	fmt.Println(string(b))
	return nil
}

func cmdSearch(args []string) error {
	fs := flag.NewFlagSet("search", flag.ExitOnError)
	dir := fs.String("index", defaultDir(), "index directory")
	q := fs.String("q", "", "claim text")
	subj := fs.String("subject", "", "structured subject")
	prop := fs.String("property", "", "structured property")
	tenant := fs.String("tenant", "", "tenant whose user documents may be searched")
	k := fs.Int("k", 5, "passages to return")
	socket := fs.String("socket", "", "models daemon socket (default $KNIRV_MODELS_SOCKET or "+defaultDaemonSocket+")")
	fs.Parse(args)
	if *q == "" {
		return fmt.Errorf("-q is required")
	}
	claim := evidence.Claim{Text: *q, Subject: *subj, Property: *prop}
	sock := daemonSocket(*socket)
	up, err := daemonRunning(sock)
	if err != nil {
		return err
	}
	if up {
		if flagSet(fs, "index") {
			return refuseIndexFlagWithDaemon(sock)
		}
		data, err := searchThroughDaemon(newDaemonClient(sock), claim, *k, *tenant)
		if err != nil {
			return err
		}
		return printJSON(data)
	}
	ix, err := open(*dir)
	if err != nil {
		return err
	}
	defer ix.Close()
	r, err := ix.Search(claim, evidence.Options{K: *k, Tenant: *tenant})
	if err != nil {
		return err
	}
	b, _ := json.MarshalIndent(r, "", "  ")
	fmt.Println(string(b))
	return nil
}

func cmdVerify(args []string) error {
	fs := flag.NewFlagSet("verify", flag.ExitOnError)
	dir := fs.String("index", defaultDir(), "index directory")
	socket := fs.String("socket", "", "models daemon socket (default $KNIRV_MODELS_SOCKET or "+defaultDaemonSocket+")")
	fs.Parse(args)
	sock := daemonSocket(*socket)
	up, err := daemonRunning(sock)
	if err != nil {
		return err
	}
	var n int
	var bad []string
	if up {
		if flagSet(fs, "index") {
			return refuseIndexFlagWithDaemon(sock)
		}
		n, bad, err = verifyThroughDaemon(newDaemonClient(sock))
	} else {
		n, bad, err = evidence.VerifyStore(filepath.Join(*dir, "snapshots"))
	}
	if err != nil {
		return err
	}
	fmt.Printf("%d snapshots checked, %d corrupt\n", n, len(bad))
	for _, b := range bad {
		fmt.Println("corrupt:", b)
	}
	if len(bad) > 0 {
		return fmt.Errorf("%d corrupt snapshots", len(bad))
	}
	return nil
}

// cmdOntology loads an organization's onboarding configuration (backend_server's
// OrganizationConfig JSON) into the ontology tier. When a daemon is running the load
// goes to its POST /models/hasher/ontology/sync (or DELETE .../ontology); without one
// the index directory is written directly, under its writer lock, for building an index
// offline and for tests.
func cmdOntology(args []string) error {
	fs := flag.NewFlagSet("ontology", flag.ExitOnError)
	dir := fs.String("index", defaultDir(), "index directory")
	file := fs.String("file", "", "organization configuration JSON")
	remove := fs.String("remove", "", "retire this organization's ontology")
	socket := fs.String("socket", "", "models daemon socket (default $KNIRV_MODELS_SOCKET or "+defaultDaemonSocket+")")
	fs.Parse(args)
	if *remove == "" && *file == "" {
		return fmt.Errorf("give -file or -remove")
	}
	var cfg orgontology.Config
	if *remove == "" {
		b, err := os.ReadFile(*file)
		if err != nil {
			return err
		}
		if err := json.Unmarshal(b, &cfg); err != nil {
			return fmt.Errorf("%s: %w", *file, err)
		}
	}

	sock := daemonSocket(*socket)
	up, err := daemonRunning(sock)
	if err != nil {
		return err
	}
	if up {
		if flagSet(fs, "index") {
			return refuseIndexFlagWithDaemon(sock)
		}
		c := newDaemonClient(sock)
		var data []byte
		if *remove != "" {
			data, err = c.call(http.MethodDelete, daemonHasherPrefix+"/ontology?tenant="+url.QueryEscape(*remove), nil)
		} else {
			data, err = c.call(http.MethodPost, daemonHasherPrefix+"/ontology/sync", cfg)
		}
		if err != nil {
			return err
		}
		return printJSON(data)
	}

	ix, err := evidence.OpenWritable(*dir, "")
	if err != nil {
		return err
	}
	defer ix.Close()
	if *remove != "" {
		return orgontology.Remove(ix, *remove)
	}
	res, err := orgontology.Sync(ix, cfg)
	if err != nil {
		return err
	}
	out, _ := json.MarshalIndent(res, "", "  ")
	fmt.Println(string(out))
	return nil
}

// printJSON writes a daemon response body indented, as the direct paths print theirs.
func printJSON(data []byte) error {
	var buf bytes.Buffer
	if err := json.Indent(&buf, data, "", "  "); err != nil {
		return err
	}
	fmt.Println(buf.String())
	return nil
}
