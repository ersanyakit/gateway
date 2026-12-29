<?php
/**
 * Plugin Name: Gateway Crypto for WooCommerce
 * Description: WooCommerce siparişleri için Gateway kripto ödeme sayfası ve imzalı ödeme doğrulaması.
 * Version: 1.0.0
 * Requires at least: 6.5
 * Requires PHP: 8.0
 * Requires Plugins: woocommerce
 * WC requires at least: 8.3
 * Text Domain: gateway-crypto
 */
namespace GatewayCrypto;

use Automattic\WooCommerce\Utilities\FeaturesUtil;
use Automattic\WooCommerce\Blocks\Payments\Integrations\AbstractPaymentMethodType;

defined('ABSPATH') || exit;

require_once __DIR__ . '/client.php';
require_once __DIR__ . '/orders.php';

add_action('before_woocommerce_init', static function () {
    if (class_exists(FeaturesUtil::class)) {
        FeaturesUtil::declare_compatibility('custom_order_tables', __FILE__, true);
        FeaturesUtil::declare_compatibility('cart_checkout_blocks', __FILE__, true);
    }
});

add_action('plugins_loaded', static function () {
    if (!class_exists('WC_Payment_Gateway')) {
        return;
    }
    require_once __DIR__ . '/gateway.php';
    add_filter('woocommerce_payment_gateways', static function ($methods) {
        $methods[] = Gateway::class;
        return $methods;
    });
    add_action(Orders::POLL, [Orders::class, 'poll'], 10, 2);
    add_action('woocommerce_thankyou_' . Orders::METHOD, [Orders::class, 'verify']);
    add_action('woocommerce_api_' . Orders::METHOD, static function () {
        if (($_SERVER['REQUEST_METHOD'] ?? '') !== 'POST') {
            wp_send_json(['received' => false], 405);
        }
        $body = file_get_contents('php://input', false, null, 0, 1048577);
        $status = Orders::webhook(
            (string) $body,
            (string) ($_SERVER['HTTP_X_GATEWAY_TIMESTAMP'] ?? ''),
            (string) ($_SERVER['HTTP_X_GATEWAY_SIGNATURE'] ?? '')
        );
        wp_send_json(['received' => $status === 200], $status);
    });

    add_filter('woocommerce_order_actions', static function ($actions, $order) {
        if ($order && $order->get_payment_method() === Orders::METHOD && $order->has_status('pending')) {
            $actions['gateway_crypto_verify'] = __('Gateway ödemesini doğrula', 'gateway-crypto');
        }
        return $actions;
    }, 10, 2);
    add_action('woocommerce_order_action_gateway_crypto_verify', static function ($order) {
        if (!Orders::verify($order->get_id())) {
            $order->add_order_note(__('Gateway ödemesi doğrulanamadı. Sipariş durumu değişmedi.', 'gateway-crypto'));
        }
    });
});

add_action('woocommerce_blocks_payment_method_type_registration', static function ($registry) {
    if (class_exists(AbstractPaymentMethodType::class)) {
        require_once __DIR__ . '/blocks.php';
        $registry->register(new Blocks());
    }
});
