package agent

import (
	"bytes"
	"context"
	"crypto/rsa"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/Vortex-art-01/mertic/internal/crypto"
	"github.com/Vortex-art-01/mertic/internal/gzippool"
	"github.com/Vortex-art-01/mertic/internal/hash"
	"github.com/Vortex-art-01/mertic/internal/model"
	"github.com/Vortex-art-01/mertic/internal/realip"
	"github.com/Vortex-art-01/mertic/internal/retry"
)

// Client отправляет метрики на сервер. Тело запроса он сжимает gzip, а если
// задан открытый ключ сервера, шифрует сжатое тело и помечает запрос
// заголовком [crypto.Header] (как именно шифруется тело, описано в пакете
// crypto). Если задан ключ подписи, клиент передаёт в заголовке HashSHA256
// подпись HMAC-SHA256 от исходного, несжатого тела. В заголовке
// [realip.Header] клиент передаёт IP-адрес хоста, с которого ходит на сервер:
// по нему сервер проверяет доверенную подсеть. Отправку, которая не дошла до
// сервера или получила в ответ 429 или 5xx, клиент повторяет с паузами 1s, 3s,
// 5s.
type Client struct {
	baseURL    string
	key        string
	publicKey  *rsa.PublicKey
	httpClient *http.Client
	delays     []time.Duration
}

// NewClient возвращает клиент сервера по адресу baseURL со схемой, например
// http://localhost:8080. Пустой key выключает подпись, а publicKey, равный nil,
// — шифрование.
func NewClient(baseURL, key string, publicKey *rsa.PublicKey) *Client {
	return &Client{
		baseURL:    baseURL,
		key:        key,
		publicKey:  publicKey,
		httpClient: &http.Client{},
		delays:     retry.DefaultDelays(),
	}
}

// SendBatch отправляет метрики одним запросом POST /updates/; пустой пакет не
// отправляется. Если сервер так и не принял пакет, ошибка содержит
// [*TransportError], когда сервер недоступен, или [*StatusError], когда он
// ответил не 200; достать их можно через errors.As.
func (c *Client) SendBatch(ctx context.Context, metrics []model.Metrics) error {
	if len(metrics) == 0 {
		return nil
	}

	body, err := json.Marshal(metrics)
	if err != nil {
		return fmt.Errorf("marshal batch of %d: %w", len(metrics), err)
	}

	if err := c.post(ctx, "/updates/", body); err != nil {
		return fmt.Errorf("send batch of %d: %w", len(metrics), err)
	}

	return nil
}

func gzipped(data []byte) ([]byte, error) {
	var buf bytes.Buffer

	zw := gzippool.Get(&buf)
	defer gzippool.Put(zw)

	if _, err := zw.Write(data); err != nil {
		return nil, err
	}

	if err := zw.Close(); err != nil {
		return nil, err
	}

	return buf.Bytes(), nil
}

func (c *Client) post(ctx context.Context, path string, body []byte) error {
	var sign string
	if c.key != "" {
		sign = hash.Sign(body, c.key)
	}

	payload, err := gzipped(body)
	if err != nil {
		return fmt.Errorf("compress: %w", err)
	}

	// Шифруется уже сжатое тело: шифротекст неотличим от случайных байт и не
	// сжимается. Шифруется оно один раз на все попытки: повтор того же
	// шифротекста ничего нового не раскрывает.
	if c.publicKey != nil {
		if payload, err = crypto.Encrypt(c.publicKey, payload); err != nil {
			return fmt.Errorf("encrypt: %w", err)
		}
	}

	return retry.DoWith(ctx, c.delays, retriable, func() error {
		return c.do(ctx, path, payload, sign)
	})
}

func (c *Client) do(ctx context.Context, path string, body []byte, sign string) error {
	url := c.baseURL + path

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("build request to %s: %w", url, err)
	}

	// Адрес определяется заново на каждую попытку: у хоста он может смениться
	// (DHCP, VPN), а имя сервера, которое не резолвилось в прошлый раз, может
	// разрешиться в этот. Если адрес не определился, до сервера нет маршрута и
	// запрос всё равно не дойдёт. Это ошибка транспорта, и отправку стоит
	// повторить.
	ip, err := realip.Outbound(ctx, req.URL.Hostname())
	if err != nil {
		return &TransportError{URL: url, Err: fmt.Errorf("detect agent IP: %w", err)}
	}

	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Content-Encoding", "gzip")
	req.Header.Set(realip.Header, ip.String())

	if c.publicKey != nil {
		req.Header.Set(crypto.Header, crypto.Scheme)
	}

	if sign != "" {
		req.Header.Set(hash.Header, sign)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return &TransportError{URL: url, Err: err}
	}
	defer resp.Body.Close()

	_, _ = io.Copy(io.Discard, resp.Body)

	if resp.StatusCode != http.StatusOK {
		return &StatusError{Code: resp.StatusCode, Status: resp.Status}
	}

	return nil
}
