<?php
namespace GatewayCrypto;

defined('ABSPATH') || exit;

final class Gateway extends \WC_Payment_Gateway {
    public function __construct() {
        $this->id = Orders::METHOD;
        $this->has_fields = false;
        $this->supports = ['products'];
        $this->method_title = 'Gateway Crypto';
        $this->method_description = sprintf(
            __('Gateway alan adınız için webhook bildirimlerini bu adrese gönderin. %s', 'gateway-crypto'),
            esc_html(WC()->api_request_url($this->id, true))
        );
        $this->init_form_fields();
        $this->init_settings();
        $this->enabled = $this->get_option('enabled', 'no');
        $this->title = $this->get_option('title');
        $this->description = $this->get_option('description');
        add_action('woocommerce_update_options_payment_gateways_' . $this->id, [$this, 'process_admin_options']);
        add_filter('woocommerce_settings_api_sanitized_fields_' . $this->id, [$this, 'validate_settings']);
    }

    public function init_form_fields() {
        $this->form_fields = [
            'enabled' => [
                'title' => __('Ödeme yöntemi', 'gateway-crypto'),
                'label' => __('Gateway ile kripto ödemelerini etkinleştir', 'gateway-crypto'),
                'type' => 'checkbox', 'default' => 'no',
            ],
            'title' => [
                'title' => __('Başlık', 'gateway-crypto'), 'type' => 'text',
                'default' => __('Kripto ile öde', 'gateway-crypto'),
            ],
            'description' => [
                'title' => __('Açıklama', 'gateway-crypto'), 'type' => 'text',
                'default' => __('Ödeme için Gateway sayfasında kullanacağınız ağı ve kripto varlığı seçin.', 'gateway-crypto'),
            ],
            'origin' => [
                'title' => __('Gateway adresi', 'gateway-crypto'), 'type' => 'text',
                'placeholder' => 'https://pay.example.com',
                'description' => __('API ve ödeme sayfasının ortak HTTPS adresi. Adres değiştiğinde anahtarları yeniden girin.', 'gateway-crypto'),
            ],
        ];
        foreach (['api_key' => 'API key', 'api_secret' => 'API secret', 'webhook_secret' => 'Webhook secret'] as $key => $title) {
            $this->form_fields[$key] = [
                'title' => $title, 'type' => 'password',
                'custom_attributes' => ['autocomplete' => 'new-password'],
                'description' => __('Mevcut değeri korumak için boş bırakın.', 'gateway-crypto'),
            ];
        }
    }

    // Saved credentials must never be sent back to the settings form.
    public function generate_password_html($key, $data) {
        $saved = $this->settings[$key] ?? '';
        $this->settings[$key] = '';
        $html = parent::generate_password_html($key, $data);
        $this->settings[$key] = $saved;
        return $html;
    }

    public function validate_settings($settings) {
        $old = (array) get_option($this->get_option_key(), []);
        $settings['origin'] = rtrim(trim($settings['origin'] ?? ''), '/');
        foreach (['api_key', 'api_secret', 'webhook_secret'] as $key) {
            $settings[$key] = trim($settings[$key] ?? '');
            if ($settings[$key] === '' && $settings['origin'] === ($old['origin'] ?? '')) {
                $settings[$key] = $old[$key] ?? '';
            }
        }
        if (($settings['enabled'] ?? 'no') === 'yes' && !(new Client($settings))->ready()) {
            $settings['enabled'] = 'no';
            $this->add_error(__('Geçerli HTTPS adresi ve üç anahtar gerekli. Ödeme yöntemi kapalı tutuldu.', 'gateway-crypto'));
        }
        return $settings;
    }

    public function is_available() {
        return parent::is_available() && Orders::client()->ready();
    }

    public function process_payment($order_id) {
        try {
            $order = wc_get_order($order_id);
            if (!$order || !$this->is_available()) {
                throw new \RuntimeException('gateway unavailable');
            }
            $url = Orders::start($order, $this->get_return_url($order));
            return ['result' => 'success', 'redirect' => $url];
        } catch (\Throwable $e) {
            wc_add_notice(__('Ödeme açılamadı. Siparişinizin durumunu kontrol edin veya mağazayla iletişime geçin.', 'gateway-crypto'), 'error');
            return ['result' => 'failure'];
        }
    }
}
