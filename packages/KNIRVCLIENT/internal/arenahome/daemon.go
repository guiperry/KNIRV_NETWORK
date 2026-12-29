package arenahome

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
)

// DaemonBackend is the Backend that talks to the MOD daemon (knirvmodels) over its Unix socket.
//
// Owner ruling OQ-1333 A (2026-12-28): this client serves MODEL and TRAIN routes only. Encounters and
// judgments are served from the client's own store (T-884 / T-885), so those methods return
// ErrUnavailable here until those cards land.
//
// Daemon route contract for the model and train routes (not yet served by KNIRVMODELS; a route the
// daemon does not serve answers 404, which this client maps to ErrUnavailable, so the Home API answers
// 503 until the MOD card adds the route):
//
//	GET    /models/manifest                              manifest (existing route; 501 = no manifest, 503)
//	GET    /models/home/versions/{v}/weights             200 application/octet-stream
//	POST   /models/home/versions/{v}/activate            204
//	POST   /models/home/train        body {"model":...}  202 {"job_id":...}
//	POST   /models/home/train/stop                       204
//	GET    /models/home/train/events                     200 text/event-stream, one "data: <json>" line per event
//	GET    /models/home/trials/{id}                      200 TrialResult; 409 = Trial not done (ErrNotReady)
//	GET    /models/home/regions/{id}/flag                200 Flag
//	PUT    /models/home/regions/{id}/flag   body Flag    200 Flag
//
// Status mapping: 200, 202, 204 succeed; 404, 501, 503 and transport errors are ErrUnavailable; 409 is
// ErrNotReady; anything else is an internal error.
type DaemonBackend struct {
	client *http.Client
}

// daemonBase is the URL host the Unix-socket transport ignores; the path is what matters.
const daemonBase = "http://knirvmodels"

// NewDaemonBackend returns a Backend that dials the daemon at socketPath for each call.
func NewDaemonBackend(socketPath string) *DaemonBackend {
	return &DaemonBackend{client: &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", socketPath)
		},
	}}}
}

// ListEncounters, GetEncounter, RecordJudgment and WithdrawEncounter belong to the client's own
// store (T-884 / T-885, OQ-1333 A). Until those land they answer ErrUnavailable.
func (d *DaemonBackend) ListEncounters(context.Context) ([]Encounter, error) {
	return nil, ErrUnavailable
}

func (d *DaemonBackend) GetEncounter(context.Context, string) (EncounterDetail, error) {
	return EncounterDetail{}, ErrUnavailable
}

func (d *DaemonBackend) RecordJudgment(context.Context, string, Judgment) (string, error) {
	return "", ErrUnavailable
}

func (d *DaemonBackend) WithdrawEncounter(context.Context, string) error { return ErrUnavailable }

// call sends one request to the daemon and maps the status. On error the body is already closed.
// On success the caller owns resp.Body.
func (d *DaemonBackend) call(ctx context.Context, method, path string, body any) (*http.Response, error) {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("arenahome: encode request: %w", err)
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, daemonBase+path, rd)
	if err != nil {
		return nil, fmt.Errorf("arenahome: build request: %w", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := d.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	if err := routeErr(resp); err != nil {
		resp.Body.Close()
		return nil, err
	}
	return resp, nil
}

// routeErr maps a daemon status to the Backend error set. nil means success.
func routeErr(resp *http.Response) error {
	switch resp.StatusCode {
	case http.StatusOK, http.StatusAccepted, http.StatusNoContent:
		return nil
	case http.StatusConflict:
		return ErrNotReady
	case http.StatusNotFound, http.StatusNotImplemented, http.StatusServiceUnavailable:
		return ErrUnavailable
	default:
		return fmt.Errorf("arenahome: daemon answered %d", resp.StatusCode)
	}
}

func modelPath(v string) string { return "/models/home/versions/" + url.PathEscape(v) }

func (d *DaemonBackend) Manifest(ctx context.Context) (json.RawMessage, error) {
	resp, err := d.call(ctx, http.MethodGet, "/models/manifest", nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	return json.RawMessage(b), nil
}

// Weights returns the daemon's weights stream. The caller closes it.
func (d *DaemonBackend) Weights(ctx context.Context, version string) (io.ReadCloser, error) {
	resp, err := d.call(ctx, http.MethodGet, modelPath(version)+"/weights", nil)
	if err != nil {
		return nil, err
	}
	return resp.Body, nil
}

func (d *DaemonBackend) ActivateVersion(ctx context.Context, version string) error {
	resp, err := d.call(ctx, http.MethodPost, modelPath(version)+"/activate", struct{}{})
	if err != nil {
		return err
	}
	return resp.Body.Close()
}

func (d *DaemonBackend) StartTrain(ctx context.Context, req TrainRequest) (string, error) {
	resp, err := d.call(ctx, http.MethodPost, "/models/home/train", req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var out struct {
		JobID string `json:"job_id"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return "", fmt.Errorf("arenahome: daemon train reply: %w", err)
	}
	return out.JobID, nil
}

func (d *DaemonBackend) StopTrain(ctx context.Context) error {
	resp, err := d.call(ctx, http.MethodPost, "/models/home/train/stop", struct{}{})
	if err != nil {
		return err
	}
	return resp.Body.Close()
}

// TrainEvents relays the daemon's SSE stream as TrainEvents. The channel closes when the stream
// ends or ctx is done.
func (d *DaemonBackend) TrainEvents(ctx context.Context) (<-chan TrainEvent, error) {
	resp, err := d.call(ctx, http.MethodGet, "/models/home/train/events", nil)
	if err != nil {
		return nil, err
	}
	ch := make(chan TrainEvent)
	go func() {
		defer close(ch)
		defer resp.Body.Close()
		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			data, ok := strings.CutPrefix(sc.Text(), "data: ")
			if !ok {
				continue
			}
			select {
			case ch <- TrainEvent{Data: json.RawMessage(data)}:
			case <-ctx.Done():
				return
			}
		}
	}()
	return ch, nil
}

func (d *DaemonBackend) Trial(ctx context.Context, id string) (TrialResult, error) {
	resp, err := d.call(ctx, http.MethodGet, "/models/home/trials/"+url.PathEscape(id), nil)
	if err != nil {
		return TrialResult{}, err
	}
	defer resp.Body.Close()
	var t TrialResult
	if err := json.NewDecoder(resp.Body).Decode(&t); err != nil {
		return TrialResult{}, fmt.Errorf("arenahome: daemon trial reply: %w", err)
	}
	return t, nil
}

func flagPath(region string) string {
	return "/models/home/regions/" + url.PathEscape(region) + "/flag"
}

func (d *DaemonBackend) Flag(ctx context.Context, region string) (Flag, error) {
	resp, err := d.call(ctx, http.MethodGet, flagPath(region), nil)
	if err != nil {
		return Flag{}, err
	}
	defer resp.Body.Close()
	var f Flag
	if err := json.NewDecoder(resp.Body).Decode(&f); err != nil {
		return Flag{}, fmt.Errorf("arenahome: daemon flag reply: %w", err)
	}
	return f, nil
}

func (d *DaemonBackend) SetFlag(ctx context.Context, region string, f Flag) error {
	resp, err := d.call(ctx, http.MethodPut, flagPath(region), f)
	if err != nil {
		return err
	}
	return resp.Body.Close()
}
