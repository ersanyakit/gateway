<?php
namespace GatewayCrypto;

use Automattic\WooCommerce\Blocks\Payments\Integrations\AbstractPaymentMethodType;

defined('ABSPATH') || exit;

final class Blocks extends AbstractPaymentMethodType {
    protected $name = Orders::METHOD;

    public function initialize() {
        $this->settings = (array) get_option('woocommerce_gateway_crypto_settings', []);
    }

    public function is_active() {
        return ($this->settings['enabled'] ?? '') === 'yes' && (new Client($this->settings))->ready();
    }

    public function get_payment_method_script_handles() {
        wp_register_script('gateway-crypto-blocks', plugins_url('blocks.js', __FILE__),
            ['wc-blocks-registry', 'wc-settings', 'wp-element'], '1.0.0', true);
        return ['gateway-crypto-blocks'];
    }

    public function get_payment_method_data() {
        return [
            'title' => $this->settings['title'] ?? 'Gateway Crypto',
            'description' => $this->settings['description'] ?? '',
        ];
    }
}
