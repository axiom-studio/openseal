//go:build windows

package windows

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"
	"unicode/utf16"

	"github.com/axiom-studio/openseal/pkg/computer/desktop"
)

// ocrTimeout bounds one recognition: PowerShell starts in about a second
// and a screen takes one or two more.
const ocrTimeout = 30 * time.Second

// ocrScript recognizes the text in a PNG with Windows.Media.Ocr, the OCR
// engine of Windows 10 and later, in the languages of the person's
// profile, and prints its lines as JSON. Windows PowerShell reaches WinRT
// itself, so the bridge needs no WinRT bindings of its own.
const ocrScript = `
$ErrorActionPreference = 'Stop'
[Console]::OutputEncoding = [System.Text.Encoding]::UTF8
Add-Type -AssemblyName System.Runtime.WindowsRuntime
$asTask = ([System.WindowsRuntimeSystemExtensions].GetMethods() | Where-Object {
  $_.Name -eq 'AsTask' -and $_.GetParameters().Count -eq 1 -and $_.GetParameters()[0].ParameterType.Name -eq 'IAsyncOperation` + "`" + `1'
})[0]
function Await($operation, [Type]$type) {
  $task = $asTask.MakeGenericMethod($type).Invoke($null, @($operation))
  [void]$task.Wait(-1)
  $task.Result
}
[void][Windows.Storage.StorageFile, Windows.Storage, ContentType = WindowsRuntime]
[void][Windows.Storage.Streams.IRandomAccessStream, Windows.Storage.Streams, ContentType = WindowsRuntime]
[void][Windows.Graphics.Imaging.BitmapDecoder, Windows.Graphics, ContentType = WindowsRuntime]
[void][Windows.Media.Ocr.OcrEngine, Windows.Foundation, ContentType = WindowsRuntime]
$engine = [Windows.Media.Ocr.OcrEngine]::TryCreateFromUserProfileLanguages()
if ($engine -eq $null) { throw 'no OCR language is installed: add a language with its optical character recognition feature in Settings' }
$file = Await ([Windows.Storage.StorageFile]::GetFileFromPathAsync($env:BRIDGE_IMAGE)) ([Windows.Storage.StorageFile])
$stream = Await ($file.OpenAsync([Windows.Storage.FileAccessMode]::Read)) ([Windows.Storage.Streams.IRandomAccessStream])
$decoder = Await ([Windows.Graphics.Imaging.BitmapDecoder]::CreateAsync($stream)) ([Windows.Graphics.Imaging.BitmapDecoder])
$bitmap = Await ($decoder.GetSoftwareBitmapAsync()) ([Windows.Graphics.Imaging.SoftwareBitmap])
$result = Await ($engine.RecognizeAsync($bitmap)) ([Windows.Media.Ocr.OcrResult])
$stream.Dispose()
$lines = New-Object System.Collections.Generic.List[object]
foreach ($line in $result.Lines) {
  $left = [double]::MaxValue; $top = [double]::MaxValue; $right = 0.0; $bottom = 0.0
  foreach ($word in $line.Words) {
    $r = $word.BoundingRect
    $left = [Math]::Min($left, $r.X); $top = [Math]::Min($top, $r.Y)
    $right = [Math]::Max($right, $r.X + $r.Width); $bottom = [Math]::Max($bottom, $r.Y + $r.Height)
  }
  if ($line.Words.Count -gt 0) {
    $lines.Add([ordered]@{ t = $line.Text; x = [int]$left; y = [int]$top; w = [int]($right - $left); h = [int]($bottom - $top) })
  }
}
[ordered]@{ lines = $lines.ToArray() } | ConvertTo-Json -Depth 3 -Compress
`

type ocrLine struct {
	Text   string `json:"t"`
	X      int    `json:"x"`
	Y      int    `json:"y"`
	Width  int    `json:"w"`
	Height int    `json:"h"`
}

// ReadText recognizes the lines of text in picture with Windows.Media.Ocr,
// with their bounds in picture's pixels.
func (d *Desktop) ReadText(ctx context.Context, picture image.Image) ([]desktop.TextLine, error) {
	ctx, cancel := context.WithTimeout(ctx, ocrTimeout)
	defer cancel()
	file, err := os.CreateTemp("", "helloseal-ocr-*.png")
	if err != nil {
		return nil, err
	}
	defer os.Remove(file.Name())
	err = (&png.Encoder{CompressionLevel: png.BestSpeed}).Encode(file, picture)
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return nil, err
	}
	units := utf16.Encode([]rune(ocrScript))
	encoded := make([]byte, 0, 2*len(units))
	for _, unit := range units {
		encoded = append(encoded, byte(unit), byte(unit>>8))
	}
	command := exec.CommandContext(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass",
		"-EncodedCommand", base64.StdEncoding.EncodeToString(encoded))
	command.Env = append(os.Environ(), "BRIDGE_IMAGE="+file.Name())
	command.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	if err := command.Run(); err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("recognizing the text took longer than %s; take a screenshot of a smaller region with text", ocrTimeout)
		}
		message := strings.TrimSpace(stderr.String())
		if strings.Contains(message, "no OCR language") {
			return nil, fmt.Errorf("%w: no OCR language is installed; add a language with its optical character recognition feature in Settings", desktop.ErrNoOCR)
		}
		return nil, fmt.Errorf("recognize text with Windows.Media.Ocr: %v: %s", err, message)
	}
	var raw struct {
		Lines []ocrLine `json:"lines"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(stdout.Bytes()), &raw); err != nil {
		return nil, fmt.Errorf("read Windows.Media.Ocr's answer: %w", err)
	}
	origin := picture.Bounds().Min
	lines := make([]desktop.TextLine, 0, len(raw.Lines))
	for _, line := range raw.Lines {
		if strings.TrimSpace(line.Text) == "" {
			continue
		}
		lines = append(lines, desktop.TextLine{Text: line.Text, Bounds: image.Rect(line.X, line.Y, line.X+line.Width, line.Y+line.Height).Add(origin)})
	}
	return lines, nil
}
