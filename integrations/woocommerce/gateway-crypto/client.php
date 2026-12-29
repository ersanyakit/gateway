<?php
namespace GatewayCrypto;

defined('ABSPATH') || exit;

/** Gateway v1. Only this class sends credentials, always to the configured HTTPS origin. */
final class Client {
    private const CREATE = '/api/v1/payment/create';
    private const INFO   = '/api/v1/payment/info?track_id=';

    private $settings;
    private $origin;

    public function __construct(array $settings) {
        $this->settings = $settings;
        $this->origin = rtrim(trim($settings['origin'] ?? ''), '/');
    }

    public function ready(): bool {
        if (!preg_match('~\Ahttps://[a-z0-9.-]+(?::443)?\z~i', $this->origin) ||
            !filter_var($this->origin, FILTER_VALIDATE_URL)) {
            return false;
        }
        foreach (['api_key', 'api_secret', 'webhook_secret'] as $field) {
            if (empty($this->settings[$field]) || preg_match('/[\x00-\x1f\x7f]/', $this->settings[$field])) {
                return false;
            }
        }
        return true;
    }

    /** Compare decimal strings exactly, without float conversion or rounding. */
    public static function amount($value): string {
        if (!is_string($value) || strlen($value) > 80 || !preg_match('/\A[0-9]+(?:\.[0-9]+)?\z/', $value)) {
            throw new \InvalidArgumentException('amount');
        }
        [$whole, $fraction] = array_pad(explode('.', $value, 2), 2, '');
        $whole = ltrim($whole, '0');
        $fraction = rtrim($fraction, '0');
        if ($whole === '' && $fraction === '') {
            throw new \InvalidArgumentException('zero amount');
        }
        return ($whole === '' ? '0' : $whole) . ($fraction === '' ? '' : '.' . $fraction);
    }

    private function request(string $path, array $payload = []): array {
        if (!$this->ready()) {
            throw new \RuntimeException('configuration');
        }
        $args = [
            'method' => $payload ? 'POST' : 'GET',
            'headers' => ['X-API-Key' => $this->settings['api_key'], 'Accept' => 'application/json'],
            'timeout' => 15,
            'redirection' => 0,
            'sslverify' => true,
            'limit_response_size' => 65536,
        ];
        if ($payload) {
            $body = wp_json_encode($payload, JSON_UNESCAPED_SLASHES | JSON_UNESCAPED_UNICODE);
            if (!is_string($body)) {
                throw new \RuntimeException('encoding');
            }
            $timestamp = (string) time();
            $secret = $this->settings['api_secret'];
            $signed = "POST\n" . $path . "\n" . $timestamp . "\n" . $body;
            $args['headers'] += [
                'Content-Type' => 'application/json',
                'Idempotency-Key' => $payload['order_id'],
                'X-API-Secret' => $secret,
                'X-Gateway-Timestamp' => $timestamp,
                'X-Gateway-Signature' => 'sha256=' . hash_hmac('sha256', $signed, $secret),
            ];
            $args['body'] = $body;
            $args['data_format'] = 'body';
        }
        $response = wp_safe_remote_request($this->origin . $path, $args);
        if (is_wp_error($response) || !in_array(wp_remote_retrieve_response_code($response), [200, 201], true)) {
            throw new \RuntimeException('gateway unavailable');
        }
        $result = json_decode(wp_remote_retrieve_body($response), true, 32);
        if (($result['result'] ?? '') !== 'ok' || !is_array($result['data'] ?? null)) {
            throw new \RuntimeException('response');
        }
        return $result['data'];
    }

    public function create(array $payload): array {
        $data = $this->request(self::CREATE, $payload);
        $data['checkout_url'] = $this->checkout($data);
        return $data;
    }

    public function checkout(array $data): string {
        $track = $data['track_id'] ?? '';
        if (!is_string($track) || !preg_match('/\A[a-f0-9]{48}\z/', $track)) {
            throw new \RuntimeException('session');
        }
        $url = $this->origin . '/checkout/' . $track;
        if (array_key_exists('checkout_url', $data) && $data['checkout_url'] !== $url) {
            throw new \RuntimeException('checkout origin');
        }
        return $url;
    }

    public function info(array $session): array {
        $this->checkout($session);
        return $this->request(self::INFO . rawurlencode($session['track_id']));
    }

    public function authentic(string $body, string $timestamp, string $signature): bool {
        if (!$this->ready() || strlen($body) > 1048576 || !preg_match('/\A[0-9]{10}\z/', $timestamp) ||
            abs(time() - (int) $timestamp) > 300) {
            return false;
        }
        $expected = hash_hmac('sha256', $timestamp . $body, $this->settings['webhook_secret']);
        return hash_equals('sha256=' . $expected, $signature);
    }
}
