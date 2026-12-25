//go:build darwin

package graphics

// InternalImageSize returns the backing texture size on Darwin/Metal.
// Metal natively supports arbitrary non-power-of-two 2D textures without
// mipmap restrictions, so aligning to 16 pixels avoids wasting 35-55% of
// Unified Memory on large Retina offscreen and terminal render targets.
func InternalImageSize(x int) int {
	const align = 16

	if x <= 0 {
		panic("graphics: x must be positive")
	}
	return ((x + align - 1) / align) * align
}
