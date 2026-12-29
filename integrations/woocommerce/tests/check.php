<?php
// Offline contract checks. No WordPress installation or network access is used.
use GatewayCrypto\Client;
use GatewayCrypto\Gateway;
use GatewayCrypto\Orders;

define('ABSPATH', __DIR__);
function check($condition, string $description) {
    if (!$condition) {
        throw new RuntimeException($description);
    }
}
function add_action($name, $callback) { $GLOBALS['hooks'][$name] = $callback; }
function add_filter($name, $callback) { add_action($name, $callback); }
function get_option($name, $default = false) { return $GLOBALS['options'][$name] ?? $default; }
function add_option($name, $value) {
    if (isset($GLOBALS['options'][$name])) return false;
    $GLOBALS['options'][$name] = $value;
    return true;
}
function delete_option($name) { unset($GLOBALS['options'][$name]); }
function wp_json_encode(...$args) { return json_encode(...$args); }
function wp_safe_remote_request($url, $args) {
    $GLOBALS['requests'][] = [$url, $args];
    return $GLOBALS['reply'];
}
function is_wp_error($response) { return $response === false; }
function wp_remote_retrieve_response_code($response) { return $response['code']; }
function wp_remote_retrieve_body($response) { return $response['body']; }
function respond(array $data, int $code = 200) {
    $GLOBALS['reply'] = ['code' => $code, 'body' => json_encode(['result' => 'ok', 'data' => $data])];
}
function wp_schedule_single_event($time, $hook, $args) { $GLOBALS['next'] = [$hook, $args]; }
function wp_next_scheduled() { return $GLOBALS['next'] ?? false; }
function home_url() { return 'https://shop.example.test/'; }
function wc_get_checkout_url() { return home_url() . 'checkout'; }
function wc_get_order($id) { return $id === 42 ? $GLOBALS['order'] : false; }
function WC() { return new class { function api_request_url() { return home_url() . '?wc-api=gateway_crypto'; } }; }
function __($s) { return $s; }
function esc_html($s) { return htmlspecialchars($s); }
function wc_add_notice($s) { $GLOBALS['notice'] = $s; }

class WC_Payment_Gateway {
    public $settings, $id, $has_fields, $supports, $method_title, $method_description, $form_fields, $enabled, $title, $description;
    function init_settings() { $this->settings = get_option($this->get_option_key()); }
    function get_option_key() { return 'woocommerce_gateway_crypto_settings'; }
    function get_option($key) { return $this->settings[$key] ?? ''; }
    function get_return_url() { return home_url() . 'received'; }
    function is_available() { return true; }
    function add_error($s) { $GLOBALS['error'] = $s; }
    function generate_password_html($key, $data) { return $this->get_option($key); }
}

$order = new class {
    public $meta = [], $count = 0, $status = 'pending', $total = '25.00';
    function get_id() { return 42; }
    function get_order_key() { return 'test-order-key'; }
    function get_currency() { return 'USD'; }
    function get_total() { return $this->total; }
    function get_payment_method() { return 'gateway_crypto'; }
    function needs_payment() { return !$this->count; }
    function is_paid() { return (bool) $this->count; }
    function has_status($s) { return $this->status === $s; }
    function get_meta($key) { return $this->meta[$key] ?? ''; }
    function update_meta_data($key, $value) { $this->meta[$key] = $value; }
    function save() {}
    function payment_complete($transaction) { $this->count++; return true; }
};
$origin = 'https://pay.example.test';
$options['woocommerce_gateway_crypto_settings'] = [
    'enabled' => 'yes', 'origin' => $origin, 'api_key' => 'test-key',
    'api_secret' => 'test-api', 'webhook_secret' => 'test-webhook',
];
require __DIR__ . '/../gateway-crypto/gateway-crypto.php';
$hooks['plugins_loaded']();
check($hooks['woocommerce_payment_gateways']([]) === [Gateway::class], 'classic registration');
$gateway = new Gateway();
check($gateway->generate_password_html('api_secret', []) === '', 'credential masked');
$new = $gateway->validate_settings(['origin' => 'https://other.example.test', 'enabled' => 'yes']);
check($new['api_secret'] === '' && $new['enabled'] === 'no', 'credentials not forwarded to a different site');
check(Client::amount('000.01500') === '0.015', 'exact decimals');

$ref = 'wc-42-' . substr(hash('sha256', home_url() . '|test-order-key'), 0, 24);
$session = [
    'payment_id' => 'aa123456-1234-1234-abcd-abcdef123456', 'track_id' => str_repeat('a', 48),
    'order_id' => $ref, 'amount' => '25', 'currency' => 'USD', 'link_type' => 'fixed', 'status' => 'pending',
];
$checkout = $origin . '/checkout/' . $session['track_id'];
respond(['checkout_url' => 'https://elsewhere.example.test/checkout'] + $session, 201);
check($gateway->process_payment(42)['result'] === 'failure' && !$order->meta, 'foreign redirect rejected');
respond(['checkout_url' => $checkout] + $session, 201);
check($gateway->process_payment(42) === ['result' => 'success', 'redirect' => $checkout], 'valid hosted redirect');
check($next === [Orders::POLL, [42, 0]], 'poll scheduled');
[$url, $args] = end($requests);
$headers = $args['headers'];
check($url === $origin . '/api/v1/payment/create' && $args['redirection'] === 0 && $args['sslverify'], 'HTTPS, no redirects');
check($headers['Idempotency-Key'] === $ref && $headers['X-API-Key'] === 'test-key' && $headers['X-API-Secret'] === 'test-api', 'headers');
$sign = implode("\n", ['POST', '/api/v1/payment/create', $headers['X-Gateway-Timestamp'], $args['body']]);
check($headers['X-Gateway-Signature'] === 'sha256=' . hash_hmac('sha256', $sign, 'test-api'), 'v1 body signature');
respond($session);
check($gateway->process_payment(42)['redirect'] === $checkout, 'retry resumes checkout');
[$url, $args] = end($requests);
check($args['method'] === 'GET' && !isset($args['headers']['X-API-Secret']) &&
    $url === $origin . '/api/v1/payment/info?track_id=' . $session['track_id'], 'authenticated read only');
$body = json_encode(['event_type' => 'payment_succeeded', 'order_id' => $ref, 'payment_id' => $session['payment_id'], 'session_token' => $session['track_id']]);
$ts = (string) time();
$sig = 'sha256=' . hash_hmac('sha256', $ts . $body, 'test-webhook');
$old = (string) (time() - 600);
check(Orders::webhook($body . ' ', $ts, $sig) === 401, 'body tampering');
check(Orders::webhook($body, $old, 'sha256=' . hash_hmac('sha256', $old . $body, 'test-webhook')) === 401, 'stale event');
check(Orders::webhook($body, $ts, $sig) === 503 && !$order->count, 'signed event alone cannot settle');
$paid = ['status' => 'paid', 'payment_outcome' => 'exact', 'expected_amount_raw' => '25000000', 'matched_amount_raw' => '25000000'] + $session;
foreach (['status' => 'underpaid', 'payment_outcome' => 'overpaid', 'amount' => '25.0000000000000001',
          'currency' => 'EUR', 'payment_id' => 'bb123456-1234-1234-abcd-abcdef123456',
          'track_id' => str_repeat('b', 48), 'order_id' => 'unrelated', 'matched_amount_raw' => '1'] as $field => $value) {
    respond([$field => $value] + $paid);
    check(!Orders::verify(42) && !$order->count, 'mismatch ' . $field);
}
respond($paid);
$order->status = 'cancelled';
check(!Orders::verify(42) && !$order->count, 'do not reopen a cancelled order');
$order->status = 'pending';
check(Orders::webhook($body, $ts, $sig) === 200 && $order->count === 1, 'server verified payment');
check(Orders::webhook($body, $ts, $sig) === 200 && $order->count === 1, 'duplicate event does not fulfill twice');
echo "Gateway Crypto offline checks passed.\n";
