package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const connsPerIface = 3

type Chunk struct{ start, end int64 } // inclusive

type Download struct {
	ID       int
	URL      string
	Name     string
	Path     string
	Size     int64
	Ranges   bool
	done     atomic.Int64
	last     int64
	Speed    float64
	mu       sync.Mutex
	status   string
	errMsg   string
	started  time.Time
	finished time.Time
	per      map[string]*atomic.Int64
	cancel   context.CancelFunc
}

type DownloadView struct {
	ID      int              `json:"id"`
	Name    string           `json:"name"`
	URL     string           `json:"url"`
	Size    int64            `json:"size"`
	Done    int64            `json:"done"`
	Speed   float64          `json:"speed"`
	Status  string           `json:"status"`
	Err     string           `json:"error"`
	Ranges  bool             `json:"ranges"`
	Elapsed float64          `json:"elapsed"`
	PerIf   map[string]int64 `json:"perIface"`
}

func (d *Download) setStatus(s, e string) {
	d.mu.Lock()
	d.status, d.errMsg = s, e
	if s == "done" || s == "error" || s == "canceled" {
		d.finished = time.Now()
	}
	d.mu.Unlock()
}

func (d *Download) counter(name string) *atomic.Int64 {
	d.mu.Lock()
	defer d.mu.Unlock()
	c := d.per[name]
	if c == nil {
		c = new(atomic.Int64)
		d.per[name] = c
	}
	return c
}

func (d *Download) view() DownloadView {
	d.mu.Lock()
	defer d.mu.Unlock()
	end := time.Now()
	if !d.finished.IsZero() {
		end = d.finished
	}
	v := DownloadView{d.ID, d.Name, d.URL, d.Size, d.done.Load(), d.Speed, d.status, d.errMsg, d.Ranges,
		end.Sub(d.started).Seconds(), map[string]int64{}}
	for k, c := range d.per {
		v.PerIf[k] = c.Load()
	}
	return v
}

type Engine struct {
	mgr *Manager
	dir string
	mu  sync.Mutex
	dls []*Download
	seq int
}

func NewEngine(m *Manager, dir string) *Engine { return &Engine{mgr: m, dir: dir} }

func (e *Engine) Add(raw string) (*Download, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, errors.New("enter a valid http(s) URL")
	}
	ctx, cancel := context.WithCancel(context.Background())
	e.mu.Lock()
	e.seq++
	d := &Download{ID: e.seq, URL: u.String(), Name: path.Base(u.Path), status: "probing", started: time.Now(),
		per: map[string]*atomic.Int64{}, cancel: cancel, Size: -1}
	e.dls = append(e.dls, d)
	e.mu.Unlock()
	go e.run(ctx, d)
	return d, nil
}

func (e *Engine) Cancel(id int) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, d := range e.dls {
		if d.ID == id {
			d.cancel()
		}
	}
}

func (e *Engine) Views() []DownloadView {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]DownloadView, 0, len(e.dls))
	for i := len(e.dls) - 1; i >= 0; i-- {
		out = append(out, e.dls[i].view())
	}
	return out
}

func (e *Engine) Sample(dt float64) {
	e.mgr.Sample(dt)
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, d := range e.dls {
		n := d.done.Load()
		d.Speed = 0.6*float64(n-d.last)/dt + 0.4*d.Speed
		d.last = n
	}
}

func (e *Engine) fail(d *Download, err error) {
	if errors.Is(err, context.Canceled) {
		d.setStatus("canceled", "")
	} else {
		d.setStatus("error", err.Error())
	}
}

func uniquePath(dir, name string) string {
	name = filepath.Base(name)
	if name == "." || name == "/" || name == "" {
		name = "download"
	}
	ext := filepath.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	p := filepath.Join(dir, name)
	for i := 1; ; i++ {
		_, e1 := os.Stat(p)
		_, e2 := os.Stat(p + ".part")
		if e1 != nil && e2 != nil {
			return p
		}
		p = filepath.Join(dir, fmt.Sprintf("%s (%d)%s", stem, i, ext))
	}
}

// probe asks the server for size and Range support, trying each interface until one works.
func (e *Engine) probe(ctx context.Context, d *Download, ifs []*Iface) error {
	var last error
	for _, ifc := range ifs {
		req, _ := http.NewRequestWithContext(ctx, "GET", d.URL, nil)
		req.Header.Set("Range", "bytes=0-0")
		resp, err := ifc.client.Do(req)
		if err != nil {
			last = fmt.Errorf("%s: %w", ifc.Name, err)
			continue
		}
		resp.Body.Close()
		if resp.StatusCode == 206 {
			if cr := resp.Header.Get("Content-Range"); strings.Contains(cr, "/") {
				if n, err := strconv.ParseInt(cr[strings.LastIndex(cr, "/")+1:], 10, 64); err == nil && n > 0 {
					d.Size, d.Ranges = n, true
				}
			}
		} else if resp.StatusCode == 200 {
			d.Size = resp.ContentLength
		} else {
			last = fmt.Errorf("server replied %s", resp.Status)
			continue
		}
		if cd := resp.Header.Get("Content-Disposition"); cd != "" {
			if _, p, err := mime.ParseMediaType(cd); err == nil && p["filename"] != "" {
				d.Name = p["filename"]
			}
		}
		if n, err := url.PathUnescape(d.Name); err == nil {
			d.Name = n
		}
		return nil
	}
	if last == nil {
		last = errors.New("no active network interface")
	}
	return last
}

func (e *Engine) run(ctx context.Context, d *Download) {
	ifs := e.mgr.Active()
	if err := e.probe(ctx, d, ifs); err != nil {
		e.fail(d, err)
		return
	}
	os.MkdirAll(e.dir, 0o755)
	final := uniquePath(e.dir, d.Name)
	d.Name, d.Path = filepath.Base(final), final
	f, err := os.OpenFile(final+".part", os.O_CREATE|os.O_RDWR|os.O_TRUNC, 0o644)
	if err != nil {
		e.fail(d, err)
		return
	}
	d.setStatus("downloading", "")
	if d.Ranges {
		err = e.chunked(ctx, d, f)
	} else {
		err = e.single(ctx, d, f, ifs[0])
	}
	f.Close()
	if err != nil {
		os.Remove(final + ".part")
		e.fail(d, err)
		return
	}
	if err := os.Rename(final+".part", final); err != nil {
		e.fail(d, err)
		return
	}
	d.setStatus("done", "")
}

type stallReader struct {
	r     io.Reader
	timer *time.Timer
	limit time.Duration
}

func (s *stallReader) Read(p []byte) (int, error) {
	n, err := s.r.Read(p)
	s.timer.Reset(s.limit)
	return n, err
}

func (e *Engine) single(ctx context.Context, d *Download, f *os.File, ifc *Iface) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", d.URL, nil)
	resp, err := ifc.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("server replied %s", resp.Status)
	}
	t := time.AfterFunc(30*time.Second, cancel)
	defer t.Stop()
	sr := &stallReader{resp.Body, t, 30 * time.Second}
	cnt := d.counter(ifc.Name)
	buf := make([]byte, 64<<10)
	var off int64
	for {
		n, err := sr.Read(buf)
		if n > 0 {
			if _, werr := f.WriteAt(buf[:n], off); werr != nil {
				return werr
			}
			off += int64(n)
			ifc.Bytes.Add(int64(n))
			d.done.Add(int64(n))
			cnt.Add(int64(n))
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

func (e *Engine) chunked(ctx context.Context, d *Download, f *os.File) error {
	if err := f.Truncate(d.Size); err != nil {
		return err
	}
	cs := d.Size / 64
	if cs < 1<<20 {
		cs = 1 << 20
	}
	if cs > 8<<20 {
		cs = 8 << 20
	}
	n := int((d.Size + cs - 1) / cs)
	queue := make(chan Chunk, n)
	for i := 0; i < n; i++ {
		s := int64(i) * cs
		en := s + cs - 1
		if en >= d.Size {
			en = d.Size - 1
		}
		queue <- Chunk{s, en}
	}
	var completed atomic.Int64
	finished := make(chan struct{})
	var once sync.Once
	wctx, wcancel := context.WithCancel(ctx)
	defer wcancel()

	var rmu sync.Mutex
	running := map[string]int{}
	spawn := func() {
		for _, ifc := range e.mgr.Active() {
			name := ifc.Name
			rmu.Lock()
			for running[name] < connsPerIface {
				running[name]++
				go func() {
					e.worker(wctx, d, f, name, queue, &completed, int64(n), func() { once.Do(func() { close(finished) }) })
					rmu.Lock()
					running[name]--
					rmu.Unlock()
				}()
			}
			rmu.Unlock()
		}
	}
	spawn()
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case <-finished:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
			e.mgr.Refresh()
			spawn()
		}
	}
}

func (e *Engine) worker(ctx context.Context, d *Download, f *os.File, name string, queue chan Chunk, completed *atomic.Int64, total int64, fin func()) {
	fails := 0
	cnt := d.counter(name)
	for {
		var c Chunk
		select {
		case <-ctx.Done():
			return
		case c = <-queue:
		}
		client := e.mgr.Client(name)
		if client == nil { // interface disabled or unplugged: hand the chunk back and stop
			queue <- c
			return
		}
		ifc := e.mgr.get(name)
		err := fetch(ctx, client, d, f, &c, ifc, cnt)
		if err == nil {
			if completed.Add(1) == total {
				fin()
			}
			fails = 0
			continue
		}
		queue <- c // c.start already advanced past written bytes
		if ctx.Err() != nil {
			return
		}
		fails++
		wait := time.Duration(fails) * time.Second
		if wait > 8*time.Second {
			wait = 8 * time.Second
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

func (m *Manager) get(name string) *Iface {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.ifaces[name]
}

func fetch(ctx context.Context, client *http.Client, d *Download, f *os.File, c *Chunk, ifc *Iface, cnt *atomic.Int64) error {
	if c.start > c.end {
		return nil
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", d.URL, nil)
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", c.start, c.end))
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 206 {
		return fmt.Errorf("server replied %s", resp.Status)
	}
	t := time.AfterFunc(20*time.Second, cancel)
	defer t.Stop()
	sr := &stallReader{io.LimitReader(resp.Body, c.end-c.start+1), t, 20 * time.Second}
	buf := make([]byte, 64<<10)
	for {
		n, err := sr.Read(buf)
		if n > 0 {
			if _, werr := f.WriteAt(buf[:n], c.start); werr != nil {
				return werr
			}
			c.start += int64(n)
			ifc.Bytes.Add(int64(n))
			d.done.Add(int64(n))
			cnt.Add(int64(n))
		}
		if err == io.EOF {
			if c.start > c.end {
				return nil
			}
			return io.ErrUnexpectedEOF
		}
		if err != nil {
			return err
		}
	}
}
