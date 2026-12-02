// SPDX-License-Identifier: AGPL-3.0-only

package helper

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
)

// A project's logs: the last lines of each of its containers, through the
// engine, with their times, merged in time order. Following is asking
// again with the time of the last line seen.

// composeLogs reads the last lines of a project's containers.
func (d *Docker) composeLogs(ctx context.Context, _ helperapi.Caller, q helperapi.DockerComposeLogsRequest) (helperapi.DockerComposeLogs, error) {
	out := helperapi.DockerComposeLogs{Lines: []helperapi.DockerComposeLogLine{}}
	c, err := d.Engine(ctx)
	if err != nil {
		return out, err
	}
	list, err := projectContainers(ctx, c, q.Name)
	if err != nil {
		return out, engineErrOf(err)
	}
	if _, panel := d.record(q.Name); !panel && len(list) == 0 {
		return out, dockerErr(helperapi.CodeDockerComposeUnknown, map[string]any{"name": q.Name})
	}
	tail := q.Tail
	if tail == 0 {
		tail = helperapi.DockerComposeLogsDefault
	}
	query := url.Values{"stdout": {"1"}, "stderr": {"1"}, "timestamps": {"1"}, "tail": {strconv.Itoa(tail)}}
	var since time.Time
	if q.Since != "" {
		since, _ = time.Parse(time.RFC3339Nano, q.Since)
		// The engine takes whole seconds and later; the lines up to the
		// one already seen are dropped below.
		query.Set("since", strconv.FormatInt(since.Unix(), 10))
	}
	sort.SliceStable(list, func(i, j int) bool { return list[i].name() < list[j].name() })
	type timed struct {
		at   time.Time
		line helperapi.DockerComposeLogLine
	}
	var lines []timed
	read := 0
	for _, ct := range list {
		service := ct.Labels[labelComposeService]
		if q.Service != "" && service != q.Service {
			continue
		}
		if read++; read > composeLogContainers {
			out.Truncated = true
			break
		}
		got, truncated, err := containerLog(ctx, func(ctx context.Context) (io.ReadCloser, error) {
			return c.Stream(ctx, "GET", "/containers/"+ct.ID+"/logs", query, nil, nil)
		})
		if err != nil {
			return out, engineErrOf(err)
		}
		out.Truncated = out.Truncated || truncated
		for _, l := range got {
			if !since.IsZero() && !l.at.After(since) {
				continue
			}
			lines = append(lines, timed{at: l.at, line: helperapi.DockerComposeLogLine{Service: service, Container: ct.name(),
				Time: l.time, Stream: l.stream, Text: l.text}})
		}
	}
	sort.SliceStable(lines, func(i, j int) bool { return lines[i].at.Before(lines[j].at) })
	if len(lines) > tail {
		lines = lines[len(lines)-tail:]
	}
	for _, l := range lines {
		out.Lines = append(out.Lines, l.line)
	}
	return out, nil
}

// logLine is a line of a container's log.
type logLine struct {
	at     time.Time
	time   string
	stream string
	text   string
}

// containerLog reads a container's log, at most composeLogBytes of it.
func containerLog(ctx context.Context, open func(context.Context) (io.ReadCloser, error)) ([]logLine, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	body, err := open(ctx)
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = body.Close() }()
	data, err := io.ReadAll(io.LimitReader(body, composeLogBytes+1))
	if err != nil {
		return nil, false, fmt.Errorf("reading the log: %w", err)
	}
	truncated := len(data) > composeLogBytes
	if truncated {
		data = data[:composeLogBytes]
	}
	return parseContainerLog(data), truncated, nil
}

// parseContainerLog reads a log as the engine sends it: in frames of
// stdout and stderr for a container without a TTY (an 8-byte header: the
// stream, three zeros, the length), as it is for one with a TTY. Each line
// starts with its time (timestamps=1).
func parseContainerLog(data []byte) []logLine {
	var out []logLine
	if !multiplexed(data) {
		return appendLogLines(out, "", data)
	}
	for len(data) >= 8 {
		stream := ""
		switch data[0] {
		case 1:
			stream = "stdout"
		case 2:
			stream = "stderr"
		}
		size := int(binary.BigEndian.Uint32(data[4:8]))
		data = data[8:]
		if size > len(data) {
			size = len(data)
		}
		out = appendLogLines(out, stream, data[:size])
		data = data[size:]
	}
	return out
}

// multiplexed reports a log in frames: a log with times starts with a
// digit otherwise.
func multiplexed(data []byte) bool {
	return len(data) >= 8 && data[0] <= 2 && data[1] == 0 && data[2] == 0 && data[3] == 0
}

// logEscapes are terminal escapes (colours, titles), which a page shows as
// garbage.
var logEscapes = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]|\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)|\x1b[@-Z\\-_]`)

func appendLogLines(out []logLine, stream string, data []byte) []logLine {
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 0, 64<<10), composeLogBytes+1)
	for sc.Scan() {
		raw := strings.TrimRight(sc.Text(), "\r")
		if raw == "" {
			continue
		}
		l := logLine{stream: stream, text: raw}
		if ts, rest, ok := strings.Cut(raw, " "); ok {
			if at, err := time.Parse(time.RFC3339Nano, ts); err == nil {
				l.at, l.time, l.text = at, ts, rest
			}
		}
		l.text = strings.ToValidUTF8(logEscapes.ReplaceAllString(strings.ReplaceAll(l.text, "\r", ""), ""), "�")
		out = append(out, l)
	}
	return out
}
