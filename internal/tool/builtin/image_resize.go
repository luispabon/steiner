package builtin

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	_ "image/gif"  // register GIF decoder for image.Decode
	_ "image/jpeg" // register JPEG decoder for image.Decode
	"image/png"
	_ "image/png" // register PNG decoder for image.Decode
)

const (
	maxImageDimension = 2048
	// maxDecodePixels rejects decompression bombs before image.Decode allocates the pixel buffer.
	maxDecodePixels = 64 << 20
)

// ResizeImageIfNeeded caps the longest side at 2048px preserving aspect ratio.
// Returns resized PNG bytes plus new width/height.
// If image already fits within 2048px on both sides, returns original bytes unchanged
// (no re-encode) along with actual dimensions.
func ResizeImageIfNeeded(data []byte) (out []byte, width, height int, err error) {
	return resizeImageIfNeeded(data, maxImageDimension)
}

// checkImagePixels rejects a decompression bomb from its header before
// image.Decode allocates the pixel buffer. A header no registered decoder
// recognises passes, so image.Decode still reports the format error itself.
func checkImagePixels(data []byte) error {
	config, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil
	}
	if int64(config.Width)*int64(config.Height) > maxDecodePixels {
		return fmt.Errorf("image dimensions %dx%d exceed %d pixel limit", config.Width, config.Height, maxDecodePixels)
	}
	return nil
}

func resizeImageIfNeeded(data []byte, maxDimension int) (out []byte, width, height int, err error) {
	if err := checkImagePixels(data); err != nil {
		return nil, 0, 0, err
	}

	// Decode the image to determine its dimensions and original format.
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, 0, 0, fmt.Errorf("decode image: %w", err)
	}

	bounds := img.Bounds()
	width = bounds.Max.X
	height = bounds.Max.Y

	// If both dimensions are within the limit, return original bytes unchanged.
	if width <= maxDimension && height <= maxDimension {
		return data, width, height, nil
	}

	// Calculate scale factor based on the longest dimension.
	maxDim := width
	if height > maxDim {
		maxDim = height
	}

	scale := float64(maxDimension) / float64(maxDim)
	newWidth := int(float64(width) * scale)
	newHeight := int(float64(height) * scale)

	// Clamp to minimum of 1 to avoid zero-dimension images.
	if newWidth < 1 {
		newWidth = 1
	}
	if newHeight < 1 {
		newHeight = 1
	}

	// Create a new NRGBA image with the target dimensions.
	// NRGBA stores non-premultiplied alpha, avoiding double-premultiplication
	// when retrieving premultiplied values from img.At().
	resized := image.NewNRGBA(image.Rect(0, 0, newWidth, newHeight))

	// Simple nearest-neighbor scaling using stdlib image/draw.CatmullRom or basic pixel mapping.
	// Use draw.Copy as a baseline and interpolate via nearest-neighbor lookup.
	for py := 0; py < newHeight; py++ {
		for px := 0; px < newWidth; px++ {
			// Map new pixel back to original image coordinates.
			srcX := (px * width) / newWidth
			srcY := (py * height) / newHeight

			// Clamp to valid range (should not be needed if math is right).
			if srcX >= width {
				srcX = width - 1
			}
			if srcY >= height {
				srcY = height - 1
			}

			// Get the color from the original image at this nearest point.
			// img.At().RGBA() returns alpha-premultiplied 16-bit values.
			// Convert to NRGBA to store unpremultiplied values.
			c := img.At(srcX, srcY)
			nrgba := color.NRGBAModel.Convert(c).(color.NRGBA)
			resized.SetNRGBA(px, py, nrgba)
		}
	}

	// Encode the resized image as PNG.
	buf := bytes.NewBuffer(nil)
	if err := png.Encode(buf, resized); err != nil {
		return nil, 0, 0, fmt.Errorf("encode resized image: %w", err)
	}

	return buf.Bytes(), newWidth, newHeight, nil
}
