// Package woocommerce packages only the plugin runtime for WordPress uploads.
package woocommerce

import (
	"archive/zip"
	"bytes"
	"embed"
	"github.com/gofiber/fiber/v3"
	"sync"
)

//go:embed gateway-crypto/*.js gateway-crypto/*.php
var plugin embed.FS

var archive = sync.OnceValues(func() ([]byte, error) {
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	if err := w.AddFS(plugin); err != nil {
		return nil, err
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
})

func Download(c fiber.Ctx) error {
	data, err := archive()
	if err != nil {
		return c.SendStatus(fiber.StatusInternalServerError)
	}
	c.Attachment("gateway-crypto.zip")
	c.Type("zip")
	return c.Send(data)
}
