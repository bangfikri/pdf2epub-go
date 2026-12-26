package pdf

import (
	"context"
	"errors"
	"os/exec"
	"time"
)

const (
	timeoutQuick  = 60 * time.Second
	timeoutOCR    = 90 * time.Second
	timeoutLayout = 300 * time.Second
)

// Dependencies reports availability of external CLI tools used by pdf2epub-go.
type Dependencies struct {
	PDFBackend   bool `json:"pdf_backend"`
	TesseractOCR bool `json:"tesseract_ocr"`
	EPUBCheck    bool `json:"epubcheck"`
	QPDF         bool `json:"qpdf"`
}

// CheckDependencies verifies required and optional external tools on PATH.
func CheckDependencies() Dependencies {
	hasPoppler := hasBin("pdfinfo") && hasBin("pdftohtml") && hasBin("pdftoppm")
	return Dependencies{
		PDFBackend:   hasPoppler,
		TesseractOCR: hasBin("tesseract"),
		EPUBCheck:    hasBin("epubcheck"),
		QPDF:         hasBin("qpdf"),
	}
}

// BackendName returns a human-readable backend name for /api/health and CLI output.
func BackendName() string {
	if hasBin("pdfinfo") && hasBin("pdftohtml") && hasBin("pdftoppm") {
		return "poppler"
	}
	return "none"
}

func hasBin(name string) bool {
	_, err := exec.LookPath(name)
	return err == nil
}

func runCombinedTimeout(timeout time.Duration, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return exec.CommandContext(ctx, name, args...).CombinedOutput()
}

func runOutputTimeout(timeout time.Duration, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return exec.CommandContext(ctx, name, args...).Output()
}

// runQPDFTimeout treats qpdf exit code 0 (ok) and 3 (warnings only) as success.
func runQPDFTimeout(timeout time.Duration, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "qpdf", args...).CombinedOutput()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) && ee.ExitCode() == 3 {
			return out, nil
		}
	}
	return out, err
}

func runQPDFOutputTimeout(timeout time.Duration, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "qpdf", args...)
	out, err := cmd.Output()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) && ee.ExitCode() == 3 && len(out) > 0 {
			return out, nil
		}
	}
	return out, err
}
