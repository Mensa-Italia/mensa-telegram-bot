package logger

import (
	"encoding/json"
	"fmt"
	"os"
	"runtime"
	"strings"
	"sync"
	"time"
)

// Level represents the log level
type Level int

const (
	LevelDebug Level = iota
	LevelInfo
	LevelWarn
	LevelError
)

var levelNames = map[Level]string{
	LevelDebug: "DEBUG",
	LevelInfo:  "INFO",
	LevelWarn:  "WARN",
	LevelError: "ERROR",
}

var levelFromString = map[string]Level{
	"debug": LevelDebug,
	"info":  LevelInfo,
	"warn":  LevelWarn,
	"error": LevelError,
}

// LogEntry represents a structured log entry
type LogEntry struct {
	Timestamp string                 `json:"timestamp"`
	Level     string                 `json:"level"`
	Message   string                 `json:"message"`
	Caller    string                 `json:"caller,omitempty"`
	Fields    map[string]interface{} `json:"fields,omitempty"`
}

// Logger is a structured JSON logger
type Logger struct {
	mu     sync.Mutex
	level  Level
	output *os.File
}

// defaultLogger is usable before Init (at info level), so packages that log during tests or
// before main configures it never hit a nil logger.
var defaultLogger = &Logger{level: LevelInfo, output: os.Stdout}

// Init sets the log level from LOG_LEVEL ("debug", "info", "warn", "error"; anything else
// means info).
func Init(levelStr string) {
	level := LevelInfo
	if l, ok := levelFromString[strings.ToLower(levelStr)]; ok {
		level = l
	}
	defaultLogger.mu.Lock()
	defaultLogger.level = level
	defaultLogger.mu.Unlock()
}

// callerSkip is the stack depth, counted from log's own frame, of the code that actually
// called the logger:
//
//	0  (*Logger).log            — where runtime.Caller is invoked
//	1  Info / Warn / …          — the exported entry point
//	2  the real call site       ← what we report
//
// Every exported entry point must sit exactly one frame above log: one that delegated to
// another entry point would add a frame and mis-attribute the line.
//
// This was 3, which named the caller OF the function containing the log statement. Where
// that frame left application code — a goroutine's top-level function, main, a library's
// handler dispatcher — it escaped into the runtime and reported nonsense sites like
// asm_amd64.s:1771 (runtime.goexit), proc.go:290 (runtime.main) and net/http/server.go.
const callerSkip = 2

// log writes a log entry if the level is enabled
func (l *Logger) log(level Level, msg string, fields map[string]interface{}) {
	l.mu.Lock()
	defer l.mu.Unlock()

	if level < l.level {
		return
	}

	// Get caller information
	_, file, line, ok := runtime.Caller(callerSkip)
	caller := ""
	if ok {
		// Get just the filename, not the full path
		parts := strings.Split(file, "/")
		if len(parts) > 0 {
			caller = fmt.Sprintf("%s:%d", parts[len(parts)-1], line)
		}
	}

	entry := LogEntry{
		Timestamp: time.Now().UTC().Format(time.RFC3339),
		Level:     levelNames[level],
		Message:   msg,
		Caller:    caller,
		Fields:    fields,
	}

	data, err := json.Marshal(entry)
	if err != nil {
		fmt.Fprintf(l.output, `{"timestamp":"%s","level":"ERROR","message":"failed to marshal log entry"}%s`,
			time.Now().UTC().Format(time.RFC3339), "\n")
		return
	}

	fmt.Fprintln(l.output, string(data))
}

// Debug logs a debug message
func Debug(msg string, fields ...map[string]interface{}) {
	var f map[string]interface{}
	if len(fields) > 0 {
		f = fields[0]
	}
	defaultLogger.log(LevelDebug, msg, f)
}

// Info logs an info message
func Info(msg string, fields ...map[string]interface{}) {
	var f map[string]interface{}
	if len(fields) > 0 {
		f = fields[0]
	}
	defaultLogger.log(LevelInfo, msg, f)
}

// Warn logs a warning message
func Warn(msg string, fields ...map[string]interface{}) {
	var f map[string]interface{}
	if len(fields) > 0 {
		f = fields[0]
	}
	defaultLogger.log(LevelWarn, msg, f)
}

// Error logs an error message
func Error(msg string, fields ...map[string]interface{}) {
	var f map[string]interface{}
	if len(fields) > 0 {
		f = fields[0]
	}
	defaultLogger.log(LevelError, msg, f)
}

// Fatal logs an error message and exits
func Fatal(msg string, fields ...map[string]interface{}) {
	var f map[string]interface{}
	if len(fields) > 0 {
		f = fields[0]
	}
	defaultLogger.log(LevelError, msg, f)
	os.Exit(1)
}
