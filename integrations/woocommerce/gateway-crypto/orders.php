<?php
namespace GatewayCrypto;

defined('ABSPATH') || exit;

final class Orders {
    public const METHOD = 'gateway_crypto';
    public const META = '_gateway_crypto_session';
    public const POLL = 'gateway_crypto_check_payment';

    public static function client(): Client {
        return new Client((array) get_option('woocommerce_gateway_crypto_settings', []));
    }

    private static function reference($order): string {
        $tag = hash('sha256', home_url('/') . '|' . $order->get_order_key());
        return 'wc-' . $order->get_id() . '-' . substr($tag, 0, 24);
    }

    private static function check($order, array $data, array $saved = []): void {
        if ($order->get_payment_method() !== self::METHOD ||
            ($data['order_id'] ?? '') !== self::reference($order) ||
            ($data['currency'] ?? '') !== $order->get_currency() ||
            Client::amount($data['amount'] ?? '') !== Client::amount((string) $order->get_total()) ||
            ($data['link_type'] ?? '') !== 'fixed' ||
            !preg_match('/\A[a-f0-9]{8}(?:-[a-f0-9]{4}){3}-[a-f0-9]{12}\z/', $data['payment_id'] ?? '')) {
            throw new \RuntimeException('order mismatch');
        }
        foreach (['track_id', 'payment_id', 'order_id', 'currency', 'amount'] as $field) {
            if ($saved && ($saved[$field] ?? null) !== ($data[$field] ?? null)) {
                throw new \RuntimeException('session mismatch');
            }
        }
    }

    public static function start($order, string $return): string {
        if (!$order || $order->get_payment_method() !== self::METHOD || !$order->needs_payment()) {
            throw new \RuntimeException('not payable');
        }
        $client = self::client();
        $saved = $order->get_meta(self::META);
        if ($saved) {
            $data = $client->info($saved);
            self::check($order, $data, $saved);
        } else {
            $data = $client->create([
                'order_id' => self::reference($order),
                'amount' => Client::amount((string) $order->get_total()),
                'currency' => $order->get_currency(),
                'success_url' => $return,
                'cancel_url' => wc_get_checkout_url(),
            ]);
            self::check($order, $data);
            $saved = array_intersect_key($data, array_flip([
                'track_id', 'payment_id', 'order_id', 'amount', 'currency', 'checkout_url',
            ]));
            $order->update_meta_data(self::META, $saved);
            $order->save();
        }
        if (($data['status'] ?? '') === 'paid') {
            if (self::verify($order->get_id())) {
                return $return;
            }
            throw new \RuntimeException('confirmation pending');
        }
        if (!in_array($data['status'] ?? '', ['pending', 'awaiting_payment'], true)) {
            throw new \RuntimeException('session not payable');
        }
        if (!wp_next_scheduled(self::POLL, [$order->get_id(), 0])) {
            wp_schedule_single_event(time() + 90, self::POLL, [$order->get_id(), 0]);
        }
        return $client->checkout($saved);
    }

    /** Only a fresh, authenticated payment/info response can fulfill an order. */
    public static function verify(int $id): bool {
        $key = 'gateway_crypto_lock_' . $id;
        if (!add_option($key, time(), '', false)) {
            if ((int) get_option($key) > time() - 180) {
                return false;
            }
            delete_option($key);
            if (!add_option($key, time(), '', false)) {
                return false;
            }
        }
        try {
            $order = wc_get_order($id);
            if (!$order || $order->get_payment_method() !== self::METHOD || $order->is_paid()) {
                return true;
            }
            $saved = $order->get_meta(self::META);
            if (!$saved || !$order->has_status('pending')) {
                return false;
            }
            $info = self::client()->info($saved);
            self::check($order, $info, $saved);
            if (($info['status'] ?? '') !== 'paid' || ($info['payment_outcome'] ?? '') !== 'exact') {
                return false;
            }
            $expected = $info['expected_amount_raw'] ?? '';
            $matched = $info['matched_amount_raw'] ?? '';
            if (!is_string($expected) || !preg_match('/\A[1-9][0-9]*\z/', $expected) || $expected !== $matched) {
                return false;
            }
            return (bool) $order->payment_complete($saved['payment_id']);
        } catch (\Throwable $e) {
            return false;
        } finally {
            delete_option($key);
        }
    }

    public static function poll(int $id, int $attempt): void {
        if (!self::verify($id) && $attempt < 19) {
            wp_schedule_single_event(time() + 120, self::POLL, [$id, $attempt + 1]);
        }
    }

    /** Signed notifications trigger a read, never an order transition by themselves. */
    public static function webhook(string $body, string $timestamp, string $signature): int {
        if (!self::client()->authentic($body, $timestamp, $signature)) {
            return 401;
        }
        $event = json_decode($body, true, 32);
        if (!is_array($event)) {
            return 400;
        }
        if (!in_array($event['event_type'] ?? '', ['payment_succeeded', 'payment.succeeded.v1'], true) ||
            !is_string($event['order_id'] ?? null) ||
            !preg_match('/\Awc-([1-9][0-9]{0,17})-[a-f0-9]{24}\z/', $event['order_id'] ?? '', $parts)) {
            return 200;
        }
        $order = wc_get_order((int) $parts[1]);
        if (!$order || $order->get_payment_method() !== self::METHOD || self::reference($order) !== $event['order_id']) {
            return 200;
        }
        $saved = $order->get_meta(self::META);
        if (!$saved || ($event['session_token'] ?? '') !== $saved['track_id'] ||
            ($event['payment_id'] ?? '') !== $saved['payment_id']) {
            return 409;
        }
        return self::verify($order->get_id()) ? 200 : 503;
    }
}
