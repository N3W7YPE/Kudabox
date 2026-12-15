package main

import (
	"flag"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"log"
	"os"
	"path/filepath"
)

func writeSampleJPEG(out string) error {
	if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
		return fmt.Errorf("create output directory: %w", err)
	}
	const size = 64
	img := image.NewRGBA(image.Rect(0, 0, size, size))
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			cell := (x/8 + y/8) % 2
			r := uint8((x*4 + 32) % 256)
			g := uint8((y*4 + 64) % 256)
			b := uint8(96)
			if cell == 1 {
				r = uint8(220 - (x*2)%160)
				g = uint8(180 - (y*2)%140)
				b = uint8(80 + ((x+y)*2)%128)
			}
			img.SetRGBA(x, y, color.RGBA{R: r, G: g, B: b, A: 255})
		}
	}
	file, err := os.Create(out)
	if err != nil {
		return fmt.Errorf("create output file: %w", err)
	}
	if err := jpeg.Encode(file, img, &jpeg.Options{Quality: 85}); err != nil {
		_ = file.Close()
		return fmt.Errorf("encode jpeg: %w", err)
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("close output file: %w", err)
	}
	return nil
}

func main() {
	out := flag.String("out", "testdata/sample.jpg", "output JPEG path")
	flag.Parse()
	if err := writeSampleJPEG(*out); err != nil {
		log.Fatalf("generate sample jpeg: %v", err)
	}
	fmt.Printf("wrote %s\n", *out)
}
