package main

import (
	"archive/zip"
	"crypto/rand"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

//go:embed index.html
var indexHTML string

const (
	urlYtDlp  = "https://github.com/yt-dlp/yt-dlp/releases/latest/download/"
	urlFFmpeg = "https://github.com/yt-dlp/FFmpeg-Builds/releases/latest/download/ffmpeg-master-latest-win64-gpl.zip"
	urlDeno   = "https://github.com/denoland/deno/releases/latest/download/deno-x86_64-pc-windows-msvc.zip"
)

var (
	appDir    string
	token     string
	port      int
	mu        sync.Mutex
	setupSt   = setupState{State: "working", Message: "Start…"}
	dlDir     string
	jobs      []*Job
	nextID    = 1
	wake      = make(chan struct{}, 1)
	setupDone = make(chan struct{})
	prefsRaw  = json.RawMessage("{}")
	lastPing  time.Time
	pinged    bool
	ffmpegDir string // katalog z ffmpeg (+ffprobe)
	denoPath  string // opcjonalny runtime JS dla YouTube'a
	timeRe    = regexp.MustCompile(`^\d+(:\d{1,2}){0,2}(\.\d+)?$`)
	pctRe     = regexp.MustCompile(`\[download\]\s+([\d.]+)%`)
	ffTimeRe  = regexp.MustCompile(`time=(\d+):(\d+):(\d+(?:\.\d+)?)`)
	badName   = regexp.MustCompile(`[<>:"/\\|?*\x00-\x1f]`)
	httpc     = &http.Client{Timeout: 10 * time.Second}
)

type setupState struct {
	State   string  `json:"state"` // working | ready | error
	Message string  `json:"message"`
	Percent float64 `json:"percent"`
}

// Job – jedna pozycja w kolejce pobierania.
type Job struct {
	ID       int     `json:"id"`
	URL      string  `json:"url"`
	Title    string  `json:"title"`
	Thumb    string  `json:"thumb"`
	Fmt      string  `json:"fmt"`
	Quality  string  `json:"quality"`
	Start    float64 `json:"start"`
	End      float64 `json:"end"`
	HasStart bool    `json:"hasStart"`
	HasEnd   bool    `json:"hasEnd"`
	Status   string  `json:"status"` // queued | running | done | error | canceled
	Percent  float64 `json:"percent"`
	Message  string  `json:"message"`

	name   string
	tags   bool
	dur    float64
	cmd    *exec.Cmd
	cancel bool
}

func setSetup(state, msg string, pct float64) {
	mu.Lock()
	setupSt = setupState{state, msg, pct}
	mu.Unlock()
}

func exeName(n string) string {
	if isWindows() {
		return n + ".exe"
	}
	return n
}

func main() {
	base := os.Getenv("LOCALAPPDATA")
	if base == "" {
		base, _ = os.UserConfigDir()
	}
	appDir = filepath.Join(base, "YTMusicDL")
	_ = os.MkdirAll(appDir, 0o755)

	home, _ := os.UserHomeDir()
	dlDir = filepath.Join(home, "Downloads", "YT")
	if b, err := os.ReadFile(filepath.Join(appDir, "dir.txt")); err == nil && strings.TrimSpace(string(b)) != "" {
		dlDir = strings.TrimSpace(string(b))
	}
	if b, err := os.ReadFile(filepath.Join(appDir, "prefs.json")); err == nil && json.Valid(b) {
		prefsRaw = b
	}

	tb := make([]byte, 16)
	_, _ = rand.Read(tb)
	token = hex.EncodeToString(tb)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		fatal("Nie mogę uruchomić serwera lokalnego: " + err.Error())
	}
	port = ln.Addr().(*net.TCPAddr).Port

	mux := http.NewServeMux()
	mux.HandleFunc("/", handleIndex)
	mux.HandleFunc("/api/status", guard(handleStatus))
	mux.HandleFunc("/api/ping", guard(handlePing))
	mux.HandleFunc("/api/queue", guard(handleQueue))
	mux.HandleFunc("/api/cancel", guard(handleCancel))
	mux.HandleFunc("/api/remove", guard(handleRemove))
	mux.HandleFunc("/api/pick-folder", guard(handlePick))
	mux.HandleFunc("/api/open-folder", guard(handleOpen))
	mux.HandleFunc("/api/clipboard", guard(handleClipboard))
	mux.HandleFunc("/api/info", guard(handleInfo))
	mux.HandleFunc("/api/prefs", guard(handlePrefs))
	go http.Serve(ln, mux)

	go setup()
	go worker()
	go watchdog()

	openWindow(fmt.Sprintf("http://127.0.0.1:%d/?k=%s", port, token))
	select {} // watchdog kończy proces po zamknięciu okna
}

func watchdog() {
	start := time.Now()
	for {
		time.Sleep(2 * time.Second)
		mu.Lock()
		gone := pinged && time.Since(lastPing) > 10*time.Second
		never := !pinged && time.Since(start) > 60*time.Second
		running := hasActive()
		mu.Unlock()
		if (gone || never) && !running {
			os.Exit(0)
		}
	}
}

// ---------- zabezpieczenia ----------

func guard(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Host != fmt.Sprintf("127.0.0.1:%d", port) || r.Header.Get("X-Token") != token {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		h(w, r)
	}
}

func handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" || r.Host != fmt.Sprintf("127.0.0.1:%d", port) || r.URL.Query().Get("k") != token {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	io.WriteString(w, strings.Replace(indexHTML, "__TOKEN__", token, 1))
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

func hasActive() bool { // wywoływać z mu
	for _, j := range jobs {
		if j.Status == "queued" || j.Status == "running" {
			return true
		}
	}
	return false
}

func handleStatus(w http.ResponseWriter, r *http.Request) {
	mu.Lock()
	out := struct {
		Setup setupState `json:"setup"`
		Dir   string     `json:"dir"`
		Jobs  []*Job     `json:"jobs"`
	}{setupSt, dlDir, append([]*Job{}, jobs...)}
	b, _ := json.Marshal(out)
	mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	w.Write(b)
}

func handlePing(w http.ResponseWriter, r *http.Request) {
	mu.Lock()
	pinged, lastPing = true, time.Now()
	mu.Unlock()
	w.WriteHeader(204)
}

func handlePick(w http.ResponseWriter, r *http.Request) {
	dir := pickFolder()
	if dir != "" {
		mu.Lock()
		dlDir = dir
		mu.Unlock()
		_ = os.WriteFile(filepath.Join(appDir, "dir.txt"), []byte(dir), 0o644)
	}
	writeJSON(w, map[string]string{"dir": dir})
}

func handleOpen(w http.ResponseWriter, r *http.Request) {
	mu.Lock()
	d := dlDir
	mu.Unlock()
	_ = os.MkdirAll(d, 0o755)
	openFolder(d)
	w.WriteHeader(204)
}

func handlePrefs(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost {
		b, err := io.ReadAll(io.LimitReader(r.Body, 1<<14))
		if err != nil || !json.Valid(b) {
			http.Error(w, "bad request", 400)
			return
		}
		mu.Lock()
		prefsRaw = b
		mu.Unlock()
		_ = os.WriteFile(filepath.Join(appDir, "prefs.json"), b, 0o644)
		w.WriteHeader(204)
		return
	}
	mu.Lock()
	b := prefsRaw
	mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	w.Write(b)
}

// ---------- wykrywanie YouTube ----------

func isYouTubeHost(h string) bool {
	h = strings.ToLower(h)
	for _, d := range []string{"youtube.com", "youtu.be", "youtube-nocookie.com"} {
		if h == d || strings.HasSuffix(h, "."+d) {
			return true
		}
	}
	return false
}

// Schowek zwracamy tylko wtedy, gdy zawiera link do YouTube'a (prywatność).
func handleClipboard(w http.ResponseWriter, r *http.Request) {
	txt := strings.TrimSpace(readClipboard())
	out := ""
	if len(txt) < 500 && !strings.ContainsAny(txt, " \n\r\t") {
		if u, err := url.Parse(txt); err == nil && (u.Scheme == "http" || u.Scheme == "https") && isYouTubeHost(u.Hostname()) {
			out = txt
		}
	}
	writeJSON(w, map[string]string{"url": out})
}

// Tytuł i miniatura przez oEmbed – działa też, gdy film nie pozwala na osadzenie.
func handleInfo(w http.ResponseWriter, r *http.Request) {
	u := r.URL.Query().Get("url")
	pu, err := url.Parse(u)
	if err != nil || !isYouTubeHost(pu.Hostname()) {
		writeJSON(w, map[string]string{})
		return
	}
	resp, err := httpc.Get("https://www.youtube.com/oembed?format=json&url=" + url.QueryEscape(u))
	if err != nil {
		writeJSON(w, map[string]string{})
		return
	}
	defer resp.Body.Close()
	var o struct {
		Title  string `json:"title"`
		Author string `json:"author_name"`
		Thumb  string `json:"thumbnail_url"`
	}
	if resp.StatusCode != 200 || json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&o) != nil {
		writeJSON(w, map[string]string{})
		return
	}
	writeJSON(w, map[string]string{"title": o.Title, "author": o.Author, "thumb": o.Thumb})
}

// ---------- kolejka ----------

type req struct {
	URL     string  `json:"url"`
	Fmt     string  `json:"fmt"`     // mp3 | m4a | mp4
	Quality string  `json:"quality"` // audio: best/320/192/128, wideo: best/1080/720/480
	Start   string  `json:"start"`
	End     string  `json:"end"`
	Title   string  `json:"title"`
	Thumb   string  `json:"thumb"`
	Name    string  `json:"name"` // własna nazwa pliku (opcjonalnie)
	Tags    bool    `json:"tags"` // metadane + okładka
	Dur     float64 `json:"dur"`  // długość filmu, jeśli znana (do paska postępu)
}

func toSeconds(s string) (float64, bool, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, false, nil
	}
	if !timeRe.MatchString(s) {
		return 0, false, fmt.Errorf("Zły format czasu: „%s”. Użyj np. 90, 1:30 albo 0:01:30.", s)
	}
	total := 0.0
	for _, p := range strings.Split(s, ":") {
		v, _ := strconv.ParseFloat(p, 64)
		total = total*60 + v
	}
	return total, true, nil
}

func handleQueue(w http.ResponseWriter, r *http.Request) {
	var q req
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&q); err != nil {
		http.Error(w, "bad request", 400)
		return
	}
	fail := func(m string) { writeJSON(w, map[string]string{"error": m}) }
	q.URL = strings.TrimSpace(q.URL)
	if !strings.HasPrefix(q.URL, "http://") && !strings.HasPrefix(q.URL, "https://") {
		fail("To nie wygląda na link (musi zaczynać się od https://).")
		return
	}
	s, hasS, err1 := toSeconds(q.Start)
	e, hasE, err2 := toSeconds(q.End)
	if err1 != nil {
		fail(err1.Error())
		return
	}
	if err2 != nil {
		fail(err2.Error())
		return
	}
	if hasS && hasE && e <= s {
		fail("Czas „do” musi być większy niż „od”.")
		return
	}
	if q.Fmt != "mp4" && q.Fmt != "m4a" {
		q.Fmt = "mp3"
	}
	mu.Lock()
	if setupSt.State == "error" {
		mu.Unlock()
		fail("Przygotowanie programu nie powiodło się – uruchom go ponownie.")
		return
	}
	title := strings.TrimSpace(q.Title)
	if title == "" {
		title = q.URL
	}
	j := &Job{ID: nextID, URL: q.URL, Title: title, Thumb: q.Thumb, Fmt: q.Fmt, Quality: q.Quality,
		Start: s, End: e, HasStart: hasS, HasEnd: hasE, Status: "queued", Message: "W kolejce",
		name: strings.TrimSpace(q.Name), tags: q.Tags, dur: q.Dur}
	nextID++
	jobs = append(jobs, j)
	mu.Unlock()
	select {
	case wake <- struct{}{}:
	default:
	}
	writeJSON(w, map[string]any{"ok": true, "id": j.ID})
}

func jobID(r *http.Request) int {
	var q struct {
		ID int `json:"id"`
	}
	_ = json.NewDecoder(io.LimitReader(r.Body, 1<<10)).Decode(&q)
	return q.ID
}

func handleCancel(w http.ResponseWriter, r *http.Request) {
	id := jobID(r)
	mu.Lock()
	for _, j := range jobs {
		if j.ID != id {
			continue
		}
		switch j.Status {
		case "queued":
			j.Status, j.Message = "canceled", "Anulowano"
		case "running":
			j.cancel = true
			if j.cmd != nil {
				killTree(j.cmd)
			}
		}
	}
	mu.Unlock()
	w.WriteHeader(204)
}

// id == 0 → usuń wszystkie zakończone
func handleRemove(w http.ResponseWriter, r *http.Request) {
	id := jobID(r)
	mu.Lock()
	keep := jobs[:0]
	for _, j := range jobs {
		finished := j.Status == "done" || j.Status == "error" || j.Status == "canceled"
		if finished && (id == 0 || j.ID == id) {
			continue
		}
		keep = append(keep, j)
	}
	jobs = keep
	sort.SliceStable(jobs, func(a, b int) bool { return jobs[a].ID < jobs[b].ID })
	mu.Unlock()
	w.WriteHeader(204)
}

func worker() {
	<-setupDone
	for range wake {
		for {
			mu.Lock()
			var j *Job
			for _, c := range jobs {
				if c.Status == "queued" {
					j = c
					break
				}
			}
			if j == nil {
				mu.Unlock()
				break
			}
			j.Status, j.Message, j.Percent = "running", "Start…", 0
			dir := dlDir
			mu.Unlock()
			runJob(j, dir)
		}
	}
}

func clock(sec float64) string {
	t := int(sec)
	h, m, s := t/3600, t%3600/60, t%60
	switch {
	case h > 0:
		return fmt.Sprintf("%dh%02dm%02ds", h, m, s)
	case m > 0:
		return fmt.Sprintf("%dm%02ds", m, s)
	}
	return fmt.Sprintf("%ds", s)
}

func videoFormat(q string) string {
	h := map[string]string{"1080": "1080", "720": "720", "480": "480"}[q]
	if h == "" { // „best” – bez ograniczeń, bez wymuszania H.264
		return "bv*[ext=mp4]+ba[ext=m4a]/bv*+ba/b"
	}
	f := "[height<=" + h + "]"
	return "bv*[vcodec^=avc1]" + f + "+ba[ext=m4a]/bv*[ext=mp4]" + f + "+ba[ext=m4a]/bv*" + f + "+ba/b" + f + "/b"
}

func finish(j *Job, status, msg string, pct float64) {
	mu.Lock()
	j.Status, j.Message, j.Percent, j.cmd = status, msg, pct, nil
	mu.Unlock()
}

func setProgress(j *Job, msg string, pct float64) {
	mu.Lock()
	j.Message, j.Percent = msg, pct
	mu.Unlock()
}

func runJob(j *Job, dir string) {
	_ = os.MkdirAll(dir, 0o755)
	hasSec := j.HasStart || j.HasEnd

	// nazwa pliku
	base := "%(title)s"
	if j.name != "" {
		base = strings.ReplaceAll(strings.TrimSpace(badName.ReplaceAllString(j.name, "_")), "%", "%%")
	}
	if hasSec && j.name == "" {
		end := "end"
		if j.HasEnd {
			end = clock(j.End)
		}
		base += " [" + clock(j.Start) + "-" + end + "]"
	}

	args := []string{
		"--no-playlist", "--windows-filenames", "--newline", "--no-colors",
		"--encoding", "utf-8", "--ffmpeg-location", ffmpegDir,
		"-o", filepath.Join(dir, base+".%(ext)s"),
	}
	if denoPath != "" {
		args = append(args, "--js-runtimes", "deno:"+denoPath)
	}
	aq := map[string]string{"320": "320K", "192": "192K", "128": "128K"}[j.Quality]
	if aq == "" {
		aq = "0"
	}
	switch j.Fmt {
	case "mp4":
		args = append(args, "-f", videoFormat(j.Quality), "--merge-output-format", "mp4")
	case "m4a":
		args = append(args, "-f", "bestaudio[ext=m4a]/bestaudio/best", "-x", "--audio-format", "m4a", "--audio-quality", aq)
	default:
		args = append(args, "-f", "bestaudio/best", "-x", "--audio-format", "mp3", "--audio-quality", aq)
	}
	if j.tags {
		args = append(args, "--embed-metadata", "--embed-thumbnail", "--convert-thumbnails", "jpg")
	}
	span := 0.0
	if hasSec {
		end := "inf"
		if j.HasEnd {
			end = strconv.FormatFloat(j.End, 'f', -1, 64)
			span = j.End - j.Start
		} else if j.dur > j.Start {
			span = j.dur - j.Start
		}
		args = append(args, "--download-sections", fmt.Sprintf("*%s-%s", strconv.FormatFloat(j.Start, 'f', -1, 64), end),
			"--force-keyframes-at-cuts")
	}
	args = append(args, "--", j.URL)

	cmd := exec.Command(filepath.Join(appDir, exeName("yt-dlp")), args...)
	hideWindow(cmd)
	pr, pw := io.Pipe()
	cmd.Stdout, cmd.Stderr = pw, pw
	if err := cmd.Start(); err != nil {
		finish(j, "error", "Nie mogę uruchomić yt-dlp: "+err.Error(), 0)
		return
	}
	mu.Lock()
	j.cmd = cmd
	mu.Unlock()

	var lastErr string
	done := make(chan struct{})
	go func() {
		buf := make([]byte, 4096)
		var line []byte
		for {
			n, err := pr.Read(buf)
			for _, c := range buf[:n] {
				if c != '\n' && c != '\r' {
					line = append(line, c)
					continue
				}
				l := strings.TrimSpace(string(line))
				line = line[:0]
				if l == "" {
					continue
				}
				if m := pctRe.FindStringSubmatch(l); m != nil {
					p, _ := strconv.ParseFloat(m[1], 64)
					setProgress(j, "Pobieram… "+m[1]+"%", p)
				} else if m := ffTimeRe.FindStringSubmatch(l); m != nil && span > 0 { // postęp ffmpeg przy fragmentach
					h, _ := strconv.ParseFloat(m[1], 64)
					mi, _ := strconv.ParseFloat(m[2], 64)
					se, _ := strconv.ParseFloat(m[3], 64)
					p := (h*3600 + mi*60 + se) / span * 100
					if p > 99 {
						p = 99
					}
					setProgress(j, fmt.Sprintf("Pobieram fragment… %.0f%%", p), p)
				} else if strings.HasPrefix(l, "ERROR") {
					lastErr = l
				} else if strings.HasPrefix(l, "[ExtractAudio]") || strings.HasPrefix(l, "[Merger]") || strings.HasPrefix(l, "[VideoConvertor]") ||
					strings.HasPrefix(l, "[EmbedThumbnail]") || strings.HasPrefix(l, "[Metadata]") {
					setProgress(j, "Konwertuję…", 100)
				}
			}
			if err != nil {
				close(done)
				return
			}
		}
	}()
	err := cmd.Wait()
	pw.Close()
	<-done

	mu.Lock()
	canceled := j.cancel
	mu.Unlock()
	switch {
	case canceled:
		finish(j, "canceled", "Anulowano", 0)
	case err != nil:
		if lastErr == "" {
			lastErr = err.Error()
		}
		finish(j, "error", lastErr, 0)
	default:
		finish(j, "done", "Gotowe", 100)
	}
}

// ---------- pierwsze uruchomienie: składniki ----------

func fileExists(p string) bool { _, err := os.Stat(p); return err == nil }

func findTool(name string) string {
	if p, err := exec.LookPath(name); err == nil {
		return p
	}
	for _, d := range []string{"/opt/homebrew/bin", "/usr/local/bin", "/usr/bin"} { // aplikacje z Findera mają ubogi PATH
		p := filepath.Join(d, name)
		if fileExists(p) {
			return p
		}
	}
	return ""
}

func setup() {
	ytdlp := filepath.Join(appDir, exeName("yt-dlp"))
	ffmpegDir = appDir

	fresh := !fileExists(ytdlp)
	if fresh {
		asset := "yt-dlp.exe"
		switch runtime.GOOS {
		case "darwin":
			asset = "yt-dlp_macos"
		case "linux":
			asset = "yt-dlp_linux"
		}
		if err := download(urlYtDlp+asset, ytdlp, "Pobieram yt-dlp (jednorazowo)…"); err != nil {
			setSetup("error", "Nie udało się pobrać yt-dlp: "+err.Error()+" (sprawdź internet i uruchom ponownie)", 0)
			return
		}
		_ = os.Chmod(ytdlp, 0o755)
	}

	if isWindows() {
		ffmpeg := filepath.Join(appDir, "ffmpeg.exe")
		deno := filepath.Join(appDir, "deno.exe")
		if !fileExists(ffmpeg) {
			if err := downloadZip(urlFFmpeg, "Pobieram ffmpeg (jednorazowo, ok. 100 MB)…", map[string]string{
				"ffmpeg.exe": ffmpeg, "ffprobe.exe": filepath.Join(appDir, "ffprobe.exe")}); err != nil {
				setSetup("error", "Nie udało się pobrać ffmpeg: "+err.Error()+" (uruchom ponownie)", 0)
				return
			}
		}
		if !fileExists(deno) { // opcjonalne – pomaga YouTube'owi, brak nie blokuje
			_ = downloadZip(urlDeno, "Pobieram dodatkowy komponent (jednorazowo)…", map[string]string{"deno.exe": deno})
		}
		if fileExists(deno) {
			denoPath = deno
		}
	} else {
		ff := findTool("ffmpeg")
		if ff == "" {
			setSetup("error", "Brak ffmpeg. Zainstaluj w Terminalu: brew install ffmpeg — i uruchom program ponownie.", 0)
			return
		}
		ffmpegDir = filepath.Dir(ff)
		denoPath = findTool("deno") // opcjonalne: brew install deno
	}

	if !fresh { // aktualizacja yt-dlp przy każdym starcie (YouTube często coś zmienia)
		setSetup("working", "Sprawdzam aktualizacje yt-dlp…", 0)
		c := exec.Command(ytdlp, "-U")
		hideWindow(c)
		done := make(chan struct{})
		go func() { _ = c.Run(); close(done) }()
		select {
		case <-done:
		case <-time.After(25 * time.Second):
			_ = c.Process.Kill()
		}
	}
	setSetup("ready", "Gotowy.", 0)
	close(setupDone)
}

func download(url, dest, msg string) error {
	resp, err := http.Get(url)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	tmp := dest + ".part"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	pr := &progressReader{r: resp.Body, total: resp.ContentLength, msg: msg}
	_, err = io.Copy(f, pr)
	f.Close()
	if err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, dest)
}

type progressReader struct {
	r     io.Reader
	total int64
	read  int64
	msg   string
	last  time.Time
}

func (p *progressReader) Read(b []byte) (int, error) {
	n, err := p.r.Read(b)
	p.read += int64(n)
	if time.Since(p.last) > 200*time.Millisecond && p.total > 0 {
		p.last = time.Now()
		setSetup("working", p.msg, float64(p.read)*100/float64(p.total))
	}
	return n, err
}

func downloadZip(url, msg string, want map[string]string) error {
	tmp := filepath.Join(appDir, "download.zip")
	if err := download(url, tmp, msg); err != nil {
		return err
	}
	defer os.Remove(tmp)
	zr, err := zip.OpenReader(tmp)
	if err != nil {
		return err
	}
	defer zr.Close()
	found := 0
	for _, f := range zr.File {
		dest, ok := want[filepath.Base(f.Name)]
		if !ok || f.FileInfo().IsDir() {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return err
		}
		out, err := os.Create(dest + ".part")
		if err != nil {
			rc.Close()
			return err
		}
		_, err = io.Copy(out, rc)
		out.Close()
		rc.Close()
		if err != nil {
			return err
		}
		if err := os.Rename(dest+".part", dest); err != nil {
			return err
		}
		found++
	}
	if found == 0 {
		return fmt.Errorf("w archiwum nie znaleziono plików")
	}
	return nil
}
