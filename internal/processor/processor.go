package processor

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"

	"github.com/chai2010/webp"
	"github.com/disintegration/imaging"
	"github.com/golang/freetype"
	"github.com/jung-kurt/gofpdf"
	"github.com/sergeymakinen/go-ico"
	"golang.org/x/image/font"
)

type ResizeMethod string

const (
	Nearest  ResizeMethod = "nearest"
	Bilinear ResizeMethod = "bilinear"
	Bicubic  ResizeMethod = "bicubic"
	Lanczos  ResizeMethod = "lanczos"
)

var ResizeMethods = map[string]imaging.ResampleFilter{
	"nearest":  imaging.NearestNeighbor,
	"bilinear": imaging.Linear,
	"bicubic":  imaging.CatmullRom,
	"lanczos":  imaging.Lanczos,
}

// AllowedExtensions defines which file types may be uploaded.
var AllowedExtensions = map[string]bool{
	".jpg":  true,
	".jpeg": true,
	".png":  true,
	".gif":  true,
	".bmp":  true,
	".tiff": true,
	".tif":  true,
	".webp": true,
	".ico":  true,
}

// AllowedFormats defines which output formats may be requested.
// An empty format keeps the default (JPEG).
var AllowedFormats = map[string]bool{
	"":     true,
	"jpg":  true,
	"jpeg": true,
	"png":  true,
	"gif":  true,
	"bmp":  true,
	"tiff": true,
	"tif":  true,
	"webp": true,
	"ico":  true,
	"pdf":  true,
}

// Limits that protect against decompression bombs and oversized outputs.
const (
	// MaxInputPixels is the largest decoded image (width*height) accepted.
	MaxInputPixels = 40_000_000
	// MaxOutputDimension is the largest width or height of a processed image.
	MaxOutputDimension = 10000
	// MaxOutputPixels is the largest processed image (width*height) produced.
	MaxOutputPixels = 40_000_000
	// MaxIntermediatePixels is the largest temporary image a resize may
	// allocate between its horizontal and vertical passes.
	MaxIntermediatePixels = 40_000_000
	// maxNameLength caps the length of the user-controlled part of output names.
	maxNameLength = 100
)

var (
	// ErrImageTooLarge is returned when an input image exceeds MaxInputPixels.
	ErrImageTooLarge = errors.New("image dimensions exceed the allowed limit")
	// ErrOutputTooLarge is returned when the requested output exceeds the output limits.
	ErrOutputTooLarge = errors.New("requested output dimensions exceed the allowed limit")
	// ErrInvalidImage is returned when an input cannot be decoded as an image.
	ErrInvalidImage = errors.New("file is not a valid image")
	// ErrInvalidFormat is returned for output formats outside AllowedFormats.
	ErrInvalidFormat = errors.New("output format not allowed")
	// ErrInvalidRenameTemplate is returned for templates containing path components.
	ErrInvalidRenameTemplate = errors.New("rename template must not contain path separators or '..'")
)

// unsafeNameChars matches everything outside the allowlist for output file names.
var unsafeNameChars = regexp.MustCompile(`[^A-Za-z0-9._-]`)

// repeatedDots matches runs of dots, which are collapsed so names never contain "..".
var repeatedDots = regexp.MustCompile(`\.{2,}`)

type ProcessResult struct {
	OriginalName  string `json:"originalName"`
	ProcessedName string `json:"processedName"`
	DownloadURL   string `json:"downloadUrl,omitempty"`
	OriginalSize  string `json:"originalSize"`
	NewSize       string `json:"newSize"`
	NewFilePath   string `json:"-"` // server-side path, never sent to clients
	Error         string `json:"error,omitempty"`
}

type ProcessOptions struct {
	Operation      string
	Percentage     int
	Width          int
	Height         int
	Quality        int
	Method         string
	Format         string
	Rotation       int      // 0, 90, 180, 270
	Flip           string   // "h", "v", "both", ""
	Filters        []string // "grayscale", "sepia", "invert", "blur", "sharpen", "pixelate", "noir", "vivid"
	WatermarkPath  string
	WatermarkPos   string // "center", "top-left", etc.
	TextOverlay    string
	TextColor      string // hex
	TextSize       float64
	StripEXIF      bool
	Copyright      string
	Brightness     float64 // -100 to 100
	Contrast       float64 // -100 to 100
	Saturation     float64 // -100 to 100
	Pixelate       int     // 0 (off) to 100
	Crop           string  // "1:1", "16:9", "4:3", "none"
	Vignette       bool
	RenameTemplate string
}

// knownFilters lists the filters ProcessImage applies; anything else is ignored.
var knownFilters = map[string]bool{
	"grayscale": true,
	"invert":    true,
	"sepia":     true,
	"blur":      true,
	"sharpen":   true,
	"noir":      true,
	"vivid":     true,
	"pixelate":  true,
}

// normalizeFilters lowercases filters and drops unknown and repeated entries,
// so each filter runs at most once per image no matter how often a request
// lists it.
func normalizeFilters(filters []string) []string {
	seen := make(map[string]bool, len(knownFilters))
	var out []string
	for _, f := range filters {
		f = strings.ToLower(strings.TrimSpace(f))
		if knownFilters[f] && !seen[f] {
			seen[f] = true
			out = append(out, f)
		}
	}
	return out
}

// IsAllowedImageFile checks whether the file extension is an allowed image type.
func IsAllowedImageFile(filename string) bool {
	ext := strings.ToLower(filepath.Ext(filename))
	return AllowedExtensions[ext]
}

// IsAllowedFormat checks whether the requested output format is supported.
func IsAllowedFormat(format string) bool {
	return AllowedFormats[strings.ToLower(format)]
}

// RandomToken returns 128 bits of randomness as a hex string. It is used to
// give uploads and outputs unguessable, collision-free names.
func RandomToken() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// ValidateRenameTemplate rejects templates that try to introduce path components.
func ValidateRenameTemplate(tmpl string) error {
	if strings.ContainsAny(tmpl, `/\`) || strings.Contains(tmpl, "..") {
		return ErrInvalidRenameTemplate
	}
	return nil
}

// SanitizeFileName reduces a name to a single safe path component made of
// [A-Za-z0-9._-], without leading dots, capped at maxNameLength characters.
func SanitizeFileName(name string) string {
	name = filepath.Base(strings.ReplaceAll(name, `\`, "/"))
	name = unsafeNameChars.ReplaceAllString(name, "_")
	name = repeatedDots.ReplaceAllString(name, ".")
	name = strings.TrimLeft(name, ".")
	if len(name) > maxNameLength {
		name = name[:maxNameLength]
	}
	if name == "" {
		name = "image"
	}
	return name
}

// CheckImageDimensions reads only the image header and rejects images whose
// decoded size would exceed MaxInputPixels, before any full decode happens.
func CheckImageDimensions(path string) error {
	f, err := os.Open(filepath.Clean(path)) // #nosec G304 -- path is generated server-side from a random token.
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()

	if vErr := validateICO(f); vErr != nil {
		return vErr
	}
	cfg, _, err := image.DecodeConfig(f)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidImage, err)
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || int64(cfg.Width)*int64(cfg.Height) > MaxInputPixels {
		return ErrImageTooLarge
	}
	return nil
}

// icoMagic is the header prefix the registered ICO decoder dispatches on.
const icoMagic = "\x00\x00\x01\x00"

// validateICO checks the directory of an ICO file against the real file size
// before any decoder sees it. go-ico allocates each entry's declared size
// before reading it, so a tiny file declaring huge entries would otherwise
// trigger multi-gigabyte allocations. Detection is by content, not extension,
// because image.DecodeConfig dispatches on magic bytes. Non-ICO files pass
// through untouched. f is rewound to the start on success.
func validateICO(f *os.File) error {
	info, err := f.Stat()
	if err != nil {
		return err
	}
	var hdr [6]byte
	if _, rErr := io.ReadFull(f, hdr[:]); rErr != nil || string(hdr[:4]) != icoMagic {
		// Too short or not an ICO: let the generic decoder report it.
		_, sErr := f.Seek(0, io.SeekStart)
		return sErr
	}

	fileSize := info.Size()
	count := int64(binary.LittleEndian.Uint16(hdr[4:]))
	dirEnd := int64(len(hdr)) + 16*count
	if count == 0 || dirEnd > fileSize {
		return fmt.Errorf("%w: malformed ICO directory", ErrInvalidImage)
	}

	var entry [16]byte
	var total int64
	for i := int64(0); i < count; i++ {
		if _, rErr := io.ReadFull(f, entry[:]); rErr != nil {
			return fmt.Errorf("%w: malformed ICO directory", ErrInvalidImage)
		}
		size := int64(binary.LittleEndian.Uint32(entry[8:]))
		offset := int64(binary.LittleEndian.Uint32(entry[12:]))
		total += size
		// Entries must lie after the directory, inside the file, and (since
		// the decoder reads forward only) together fit in the remaining bytes.
		if size == 0 || offset < dirEnd || offset+size > fileSize || total > fileSize-dirEnd {
			return fmt.Errorf("%w: ICO entry exceeds file size", ErrInvalidImage)
		}
	}

	_, err = f.Seek(0, io.SeekStart)
	return err
}

// resizeBounded scales img to exactly w x h. imaging.Resize runs a horizontal
// pass first, allocating a w x srcHeight intermediate that can dwarf both the
// input and the output for very narrow or very tall images. This picks the
// pass order with the smaller intermediate and rejects resizes whose
// intermediate would still exceed MaxIntermediatePixels.
func resizeBounded(img image.Image, w, h int, filter imaging.ResampleFilter) (image.Image, error) {
	b := img.Bounds()
	srcW, srcH := b.Dx(), b.Dy()
	// Nearest-neighbour and single-axis resizes allocate only the output.
	if filter.Support <= 0 || srcW == w || srcH == h {
		return imaging.Resize(img, w, h, filter), nil
	}

	horizontalFirst := int64(w) * int64(srcH)
	verticalFirst := int64(srcW) * int64(h)
	if min(horizontalFirst, verticalFirst) > MaxIntermediatePixels {
		return nil, ErrOutputTooLarge
	}
	if horizontalFirst <= verticalFirst {
		return imaging.Resize(img, w, h, filter), nil
	}
	return imaging.Resize(imaging.Resize(img, srcW, h, filter), w, h, filter), nil
}

// fillBounded scales and center-crops img to exactly w x h, like imaging.Fill.
// imaging.Fill scales the whole image to cover the target before cropping,
// which can allocate far more than the output; cropping the source to the
// target aspect ratio first keeps every allocation bounded.
func fillBounded(img image.Image, w, h int, filter imaging.ResampleFilter) (image.Image, error) {
	b := img.Bounds()
	srcW, srcH := b.Dx(), b.Dy()
	cropW, cropH := srcW, srcH
	if int64(srcW)*int64(h) > int64(srcH)*int64(w) {
		cropW = int(int64(srcH) * int64(w) / int64(h))
	} else {
		cropH = int(int64(srcW) * int64(h) / int64(w))
	}
	cropped := imaging.CropCenter(img, max(cropW, 1), max(cropH, 1))
	return resizeBounded(cropped, w, h, filter)
}

// safeJoin joins name onto dir and verifies the result stays inside dir.
func safeJoin(dir, name string) (string, error) {
	if strings.Contains(name, "..") || !filepath.IsLocal(name) {
		return "", fmt.Errorf("output path escapes destination directory: %q", name)
	}
	joined := filepath.Join(dir, name)
	rel, err := filepath.Rel(dir, joined)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", fmt.Errorf("output path escapes destination directory: %q", name)
	}
	return joined, nil
}

func getPlatformFontPath() string {
	switch runtime.GOOS {
	case "windows":
		return "C:\\Windows\\Fonts\\arial.ttf"
	case "darwin":
		return "/Library/Fonts/Arial.ttf"
	default: // Linux and others
		paths := []string{
			"/usr/share/fonts/truetype/dejavu/DejaVuSans.ttf",
			"/usr/share/fonts/truetype/freefont/FreeSans.ttf",
			"/usr/share/fonts/TTF/DejaVuSans.ttf",
		}
		for _, p := range paths {
			if _, err := os.Stat(p); err == nil {
				return p
			}
		}
	}
	return ""
}

func CreatePDF(imagePaths []string, destPath string) error {
	pdf := gofpdf.New("P", "mm", "A4", "")
	for _, path := range imagePaths {
		pdf.AddPage()
		// Auto-size image to fit A4 width
		pdf.ImageOptions(path, 10, 10, 190, 0, false, gofpdf.ImageOptions{ImageType: "", ReadDpi: true}, 0, "")
	}
	return pdf.OutputFileAndClose(destPath)
}

// clampUint8 clamps an integer value to the [0, 255] range and returns a uint8.
// BUG-01 FIX: Replaces the old min() function which had an incorrect type
// signature (returning uint8 from int params) and shadowed the Go 1.21+ builtin.
func clampUint8(val int) uint8 {
	if val < 0 {
		return 0
	}
	if val > 255 {
		return 255
	}
	return uint8(val)
}

func applySepia(img image.Image) image.Image {
	bounds := img.Bounds()
	dst := image.NewRGBA(bounds)
	for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
		for x := bounds.Min.X; x < bounds.Max.X; x++ {
			r32, g32, b32, a32 := img.At(x, y).RGBA()
			r, g, b := float64(r32>>8), float64(g32>>8), float64(b32>>8)
			newR := clampUint8(int(0.393*r + 0.769*g + 0.189*b))
			newG := clampUint8(int(0.349*r + 0.686*g + 0.168*b))
			newB := clampUint8(int(0.272*r + 0.534*g + 0.131*b))
			dst.Set(x, y, color.RGBA{newR, newG, newB, clampUint8(int(a32 >> 8))})
		}
	}
	return dst
}

// applyVignette adds a radial darkening effect around the edges of the image.
// BUG-10 FIX: Vignette was defined in ProcessOptions but never implemented.
func applyVignette(img image.Image) image.Image {
	bounds := img.Bounds()
	dst := image.NewRGBA(bounds)
	draw.Draw(dst, dst.Bounds(), img, image.Point{}, draw.Src)

	cx := float64(bounds.Dx()) / 2.0
	cy := float64(bounds.Dy()) / 2.0
	maxDist := math.Sqrt(cx*cx + cy*cy)

	for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
		for x := bounds.Min.X; x < bounds.Max.X; x++ {
			dx := float64(x) - cx
			dy := float64(y) - cy
			dist := math.Sqrt(dx*dx + dy*dy)
			// Vignette strength: 0 at center, up to ~0.7 at corners
			normalizedDistance := dist / maxDist
			factor := 1.0 - 0.7*normalizedDistance*normalizedDistance
			if factor < 0 {
				factor = 0
			}

			cR, cG, cB, cA := img.At(x, y).RGBA()
			dst.Set(x, y, color.RGBA{
				R: uint8(float64(cR>>8) * factor),
				G: uint8(float64(cG>>8) * factor),
				B: uint8(float64(cB>>8) * factor),
				A: clampUint8(int(cA >> 8)),
			})
		}
	}
	return dst
}

// hexColorRegex validates #RRGGBB hex color strings.
var hexColorRegex = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)

// parseHexColor parses a #RRGGBB hex color string into r, g, b uint8 values.
// BUG-09 FIX: Previously used fmt.Sscanf which silently ignored parse errors,
// potentially producing invisible text (e.g. black on dark background).
// Now validates format and falls back to white on invalid input.
func parseHexColor(hexStr string) (r, g, b uint8) {
	r, g, b = 255, 255, 255 // default white
	if hexStr == "" {
		return
	}
	if !hexColorRegex.MatchString(hexStr) {
		fmt.Printf("Warning: invalid text color format %q, falling back to white\n", hexStr)
		return
	}
	_, err := fmt.Sscanf(hexStr, "#%02x%02x%02x", &r, &g, &b)
	if err != nil {
		fmt.Printf("Warning: failed to parse text color %q: %v, falling back to white\n", hexStr, err)
		r, g, b = 255, 255, 255
	}
	return
}

// checkPalette rejects paletted images with pixel indexes past the palette.
// Crafted TIFFs decode to such images, and imaging (no fixed release,
// CVE-2023-36308) indexes the palette unchecked in worker goroutines, where a
// panic would crash the whole server instead of failing the request.
func checkPalette(img image.Image) error {
	p, ok := img.(*image.Paletted)
	if !ok {
		return nil
	}
	for _, i := range p.Pix {
		if int(i) >= len(p.Palette) {
			return errors.New("invalid image: palette index out of range")
		}
	}
	return nil
}

// ProcessImage processes the image at srcPath and writes the result into destDir.
// origName is the client-supplied file name; it is only used (sanitized) to
// build a readable output name. Processing stops between steps once ctx is
// canceled.
func ProcessImage(ctx context.Context, srcPath, origName, destDir string, opts *ProcessOptions) (*ProcessResult, error) {
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if !IsAllowedFormat(opts.Format) {
		return nil, ErrInvalidFormat
	}
	if opts.RenameTemplate != "" {
		if err := ValidateRenameTemplate(opts.RenameTemplate); err != nil {
			return nil, err
		}
	}
	if err := CheckImageDimensions(srcPath); err != nil {
		return nil, err
	}

	img, err := imaging.Open(srcPath, imaging.AutoOrientation(true))
	if err != nil {
		return nil, fmt.Errorf("failed to open image: %w", err)
	}
	if pErr := checkPalette(img); pErr != nil {
		return nil, pErr
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}

	origWidthBeforeTransforms := img.Bounds().Dx()
	origHeightBeforeTransforms := img.Bounds().Dy()

	// BUG-12 FIX: StripEXIF is now functional.
	// imaging.Open with AutoOrientation already handles EXIF orientation,
	// and re-encoding the image through the pipeline naturally strips EXIF
	// metadata since we only preserve pixel data. For explicit stripping,
	// we convert to RGBA and back which ensures no metadata survives.
	if opts.StripEXIF {
		// Force re-encode through RGBA to guarantee all EXIF is removed
		rgba := image.NewRGBA(img.Bounds())
		draw.Draw(rgba, rgba.Bounds(), img, image.Point{}, draw.Src)
		img = rgba
	}

	// 1. Composition: Smart Crop
	if opts.Crop != "" && opts.Crop != "none" {
		bounds := img.Bounds()
		w, h := bounds.Dx(), bounds.Dy()
		var targetW, targetH int
		switch opts.Crop {
		case "1:1":
			size := w
			if h < w {
				size = h
			}
			targetW, targetH = size, size
		case "16:9":
			if float64(w)/float64(h) > 16.0/9.0 {
				targetH = h
				targetW = int(float64(h) * 16.0 / 9.0)
			} else {
				targetW = w
				targetH = int(float64(w) * 9.0 / 16.0)
			}
		case "4:3":
			if float64(w)/float64(h) > 4.0/3.0 {
				targetH = h
				targetW = int(float64(h) * 4.0 / 3.0)
			} else {
				targetW = w
				targetH = int(float64(w) * 3.0 / 4.0)
			}
		}
		// The target never exceeds the image, so a plain crop is enough.
		if targetW > 0 && targetH > 0 {
			img = imaging.CropCenter(img, targetW, targetH)
		}
	}

	// 2. Transformations: Rotation
	if opts.Rotation != 0 {
		img = imaging.Rotate(img, float64(opts.Rotation), image.Transparent)
	}

	// 3. Transformations: Flipping
	switch opts.Flip {
	case "h":
		img = imaging.FlipH(img)
	case "v":
		img = imaging.FlipV(img)
	case "both":
		img = imaging.FlipH(img)
		img = imaging.FlipV(img)
	}

	// 4. Filters
	for _, filter := range normalizeFilters(opts.Filters) {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		switch filter {
		case "grayscale":
			img = imaging.Grayscale(img)
		case "invert":
			img = imaging.Invert(img)
		case "sepia":
			img = applySepia(img)
		case "blur":
			img = imaging.Blur(img, 2.0)
		case "sharpen":
			img = imaging.Sharpen(img, 1.0)
		case "noir":
			img = imaging.Grayscale(img)
			img = imaging.AdjustContrast(img, 20)
			img = imaging.AdjustBrightness(img, -10)
		case "vivid":
			img = imaging.AdjustSaturation(img, 30)
			img = imaging.AdjustContrast(img, 10)
		case "pixelate":
			if opts.Pixelate > 0 {
				bounds := img.Bounds()
				w, h := bounds.Dx(), bounds.Dy()
				pxSize := opts.Pixelate
				if pxSize < 1 {
					pxSize = 1
				}
				smallW := w / pxSize
				smallH := h / pxSize
				if smallW < 1 {
					smallW = 1
				}
				if smallH < 1 {
					smallH = 1
				}
				img = imaging.Resize(img, smallW, smallH, imaging.NearestNeighbor)
				img = imaging.Resize(img, w, h, imaging.NearestNeighbor)
			}
		}
	}

	// 5. Dynamic Adjustments
	if opts.Brightness != 0 {
		img = imaging.AdjustBrightness(img, opts.Brightness)
	}
	if opts.Contrast != 0 {
		img = imaging.AdjustContrast(img, opts.Contrast)
	}
	if opts.Saturation != 0 {
		img = imaging.AdjustSaturation(img, opts.Saturation)
	}

	// 6. Vignette effect
	// BUG-10 FIX: Vignette was defined but never applied.
	if opts.Vignette {
		img = applyVignette(img)
	}

	origBounds := img.Bounds()
	origWidth, origHeight := origBounds.Dx(), origBounds.Dy()

	var newWidth, newHeight int
	// BUG-02 FIX: Guard against zero dimensions which would produce
	// a 0×0 image or panic in imaging.Resize. Also handle the "fill"
	// operation mode used by social presets (BUG-13 FIX).
	switch opts.Operation {
	case "percentage":
		newWidth = int(float64(origWidth) * float64(opts.Percentage) / 100)
		newHeight = int(float64(origHeight) * float64(opts.Percentage) / 100)
	case "dimensions":
		newWidth = opts.Width
		newHeight = opts.Height
	case "fill":
		// BUG-13 FIX: Social presets use "fill" mode which crops to fit
		// the exact dimensions rather than stretching the image.
		newWidth = opts.Width
		newHeight = opts.Height
	default:
		newWidth = origWidth
		newHeight = origHeight
	}

	// BUG-02 FIX: Ensure dimensions are at least 1px to prevent
	// zero-size image generation which causes errors or blank output.
	if newWidth < 1 {
		newWidth = 1
	}
	if newHeight < 1 {
		newHeight = 1
	}
	if newWidth > MaxOutputDimension || newHeight > MaxOutputDimension ||
		int64(newWidth)*int64(newHeight) > MaxOutputPixels {
		return nil, ErrOutputTooLarge
	}

	resampleFilter := imaging.Lanczos
	if f, ok := ResizeMethods[strings.ToLower(opts.Method)]; ok {
		resampleFilter = f
	}

	if ctx.Err() != nil {
		return nil, ctx.Err()
	}

	var resizedImg image.Image
	// BUG-13 FIX: Use a fill for the "fill" operation (social presets)
	// which crops to exact dimensions, vs a resize which stretches.
	if opts.Operation == "fill" {
		resizedImg, err = fillBounded(img, newWidth, newHeight, resampleFilter)
	} else {
		resizedImg, err = resizeBounded(img, newWidth, newHeight, resampleFilter)
	}
	if err != nil {
		return nil, err
	}

	// 7. Watermarking
	if opts.WatermarkPath != "" {
		wErr := CheckImageDimensions(opts.WatermarkPath)
		var wm image.Image
		if wErr == nil {
			wm, wErr = imaging.Open(opts.WatermarkPath)
		}
		if wErr == nil {
			resizedImg = imaging.OverlayCenter(resizedImg, wm, 0.5)
		} else {
			fmt.Printf("Warning: failed to open watermark %s: %v\n", opts.WatermarkPath, wErr)
		}
	}

	// 8. Text Overlay
	if opts.TextOverlay != "" {
		dst := image.NewRGBA(resizedImg.Bounds())
		draw.Draw(dst, dst.Bounds(), resizedImg, image.Point{}, draw.Src)

		fontPath := os.Getenv("FONT_PATH")
		if fontPath == "" {
			fontPath = getPlatformFontPath()
		}

		if fontPath != "" {
			fontBytes, fErr := os.ReadFile(filepath.Clean(fontPath)) // #nosec G304 G703 -- Font path is operator-controlled FONT_PATH or a fixed platform default, never request input.
			if fErr == nil {
				f, pErr := freetype.ParseFont(fontBytes)
				if pErr == nil {
					// BUG-09 FIX: Use validated color parsing with fallback
					r, g, b := parseHexColor(opts.TextColor)
					fg := image.NewUniform(color.RGBA{r, g, b, 255})

					c := freetype.NewContext()
					c.SetDPI(72)
					c.SetFont(f)
					size := opts.TextSize
					if size == 0 {
						size = 24
					}
					c.SetFontSize(size)
					c.SetClip(dst.Bounds())
					c.SetDst(dst)
					c.SetSrc(fg)
					c.SetHinting(font.HintingFull)

					pt := freetype.Pt(10, dst.Bounds().Dy()-10)
					if _, dErr := c.DrawString(opts.TextOverlay, pt); dErr != nil {
						fmt.Printf("Warning: failed to draw text overlay: %v\n", dErr)
					}
					resizedImg = dst
				} else {
					fmt.Printf("Warning: failed to parse font: %v\n", pErr)
				}
			} else {
				fmt.Printf("Warning: failed to load font at %s: %v\n", fontPath, fErr)
			}
		} else {
			fmt.Println("Warning: No suitable font found for text overlay")
		}
	}

	// 9. Copyright text overlay (if provided, add as small text at bottom-right)
	// BUG-11 FIX: Copyright field was defined but never used.
	if opts.Copyright != "" {
		dst := image.NewRGBA(resizedImg.Bounds())
		draw.Draw(dst, dst.Bounds(), resizedImg, image.Point{}, draw.Src)

		fontPath := os.Getenv("FONT_PATH")
		if fontPath == "" {
			fontPath = getPlatformFontPath()
		}

		if fontPath != "" {
			fontBytes, fErr := os.ReadFile(filepath.Clean(fontPath)) // #nosec G304 G703 -- Font path is operator-controlled FONT_PATH or a fixed platform default, never request input.
			if fErr == nil {
				f, pErr := freetype.ParseFont(fontBytes)
				if pErr == nil {
					fg := image.NewUniform(color.RGBA{200, 200, 200, 180})
					c := freetype.NewContext()
					c.SetDPI(72)
					c.SetFont(f)
					c.SetFontSize(12)
					c.SetClip(dst.Bounds())
					c.SetDst(dst)
					c.SetSrc(fg)
					c.SetHinting(font.HintingFull)

					// Position at bottom-right with padding
					textWidth := len(opts.Copyright) * 7 // approximate width
					xPos := dst.Bounds().Dx() - textWidth - 10
					if xPos < 10 {
						xPos = 10
					}
					pt := freetype.Pt(xPos, dst.Bounds().Dy()-10)
					if _, dErr := c.DrawString("© "+opts.Copyright, pt); dErr != nil {
						fmt.Printf("Warning: failed to draw copyright: %v\n", dErr)
					}
					resizedImg = dst
				}
			}
		}
	}

	if ctx.Err() != nil {
		return nil, ctx.Err()
	}

	fileName := SanitizeFileName(origName)
	origNameNoExt := strings.TrimSuffix(fileName, filepath.Ext(fileName))

	ext := strings.ToLower(opts.Format)
	if ext == "" || ext == "pdf" {
		ext = "jpg" // PDF intermediate is JPG
	}

	// BUG-07 FIX: Add a random suffix to prevent filename collisions when
	// multiple users upload files with the same name concurrently. The 128-bit
	// token also makes output names unguessable for other users.
	token, err := RandomToken()
	if err != nil {
		return nil, fmt.Errorf("failed to generate file name: %w", err)
	}
	baseName := "processed_" + origNameNoExt
	if opts.RenameTemplate != "" {
		baseName = strings.ReplaceAll(opts.RenameTemplate, "{name}", origNameNoExt)
	}
	// filepath.Base is redundant after the checks above but keeps the final
	// name a single path component even if the allowlists change.
	processedFileName := filepath.Base(fmt.Sprintf("%s_%s.%s", SanitizeFileName(baseName), token, ext))

	destPath, err := safeJoin(destDir, processedFileName)
	if err != nil {
		return nil, err
	}

	// BUG-03 FIX: Only apply JPEG quality option when the output format
	// is JPEG. Previously, JPEGQuality was added for all formats which
	// was misleading and could cause issues.
	var saveOpts []imaging.EncodeOption
	if (ext == "jpg" || ext == "jpeg") && opts.Quality > 0 {
		saveOpts = append(saveOpts, imaging.JPEGQuality(opts.Quality))
	}

	switch ext {
	case "webp":
		out, cErr := os.Create(filepath.Clean(destPath)) // #nosec G304
		if cErr != nil {
			return nil, fmt.Errorf("failed to create webp file: %w", cErr)
		}
		defer out.Close()
		var webpOpts *webp.Options
		if opts.Quality > 0 {
			webpOpts = &webp.Options{Lossless: false, Quality: float32(opts.Quality)}
		}
		eErr := webp.Encode(out, resizedImg, webpOpts)
		if eErr != nil {
			return nil, fmt.Errorf("failed to save webp image: %w", eErr)
		}
	case "ico":
		out, cErr := os.Create(filepath.Clean(destPath)) // #nosec G304
		if cErr != nil {
			return nil, fmt.Errorf("failed to create ico file: %w", cErr)
		}
		defer out.Close()
		eErr := ico.Encode(out, resizedImg)
		if eErr != nil {
			return nil, fmt.Errorf("failed to save ico image: %w", eErr)
		}
	default:
		sErr := imaging.Save(resizedImg, destPath, saveOpts...)
		if sErr != nil {
			return nil, fmt.Errorf("failed to save image: %w", sErr)
		}
	}

	return &ProcessResult{
		OriginalName:  fileName,
		ProcessedName: processedFileName,
		OriginalSize:  fmt.Sprintf("%dx%d", origWidthBeforeTransforms, origHeightBeforeTransforms),
		NewSize:       fmt.Sprintf("%dx%d", newWidth, newHeight),
		NewFilePath:   destPath,
	}, nil
}
