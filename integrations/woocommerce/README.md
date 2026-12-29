# WooCommerce için Gateway Crypto

Eklenti, WooCommerce sipariş tutarını ve para birimini Gateway üzerinden tahsil eder. Alıcı varlık ve ağı Gateway ödeme sayfasında seçer. Sipariş yalnızca mağaza sunucusu Gateway API'den ödemeyi doğruladığında tamamlanır.

## Kurulum

1. Gateway sitenizin `/downloads/gateway-crypto.zip` adresinden paketi indirin. WordPress 6.5+, PHP 8.0+ ve WooCommerce 8.3+ hedeflenir. WordPress yönetiminde **Eklentiler → Yeni eklenti ekle → Eklenti yükle** ile ZIP dosyasını yükleyip etkinleştirin.
2. Gateway panelinde mağazaya ayrı bir alan adı tanımlayın. API anahtarına `payment:create` ve `read` kapsamlarını verin. IP sınırı açıksa mağaza sunucusunun dış IP adresine izin verin.
3. **WooCommerce → Ayarlar → Ödemeler → Gateway Crypto** sayfasına gidin. Gateway'in herkese açık HTTPS adresini yol eklemeden girin. API ve ödeme sayfası aynı adreste olmalıdır. API anahtarını, API sırrını ve ayrı webhook sırrını girin. Eklentiyi etkinleştirip kaydedin.
4. Ödeme ayarlarında gösterilen webhook adresini Gateway panelinde ilgili alan adına girin ve webhook bildirimlerini açın. Adres genellikle `https://magaza.example/wc-api/gateway_crypto/` biçimindedir. WordPress kalıcı bağlantılarına göre değişebilir. Bildirim adresinde yönlendirme, önbellek ve etkileşimli bot kontrolü olmamalıdır.
5. Önce test ortamında sipariş oluşturun. Ödeme sayfasında mağaza para biriminin fiyat desteğini, ödeme öncesi bekleyen siparişi ve doğrulama sonrası sipariş durumunu kontrol edin. Klasik ödeme sayfası ve Checkout Block aynı sunucu akışını kullanır. Blok editöründe ödeme yöntemi listesi kapalıysa etkinleştirin.

Anahtarlar WordPress seçeneklerinde tutulur. Parola alanları kayıtlı değeri tarayıcıya geri göndermez. Aynı Gateway adresinde boş bırakılan alanların değerleri korunur. Adres değiştiğinde tüm anahtarları yeniden girin. Yönetim erişimini ve yedekleri koruyun. Mağaza ve Gateway sunucularının saatlerini eşitleyin.

## Doğrulama ve işlem takibi

- İmzalı `POST /api/v1/payment/create` isteğinde her sipariş için sabit bir tekrar anahtarı kullanılır. Mevcut ödeme oturumu yeniden kullanılır. Başka bir adrese yönlendiren yanıtlar kabul edilmez.
- İmzalı webhook, alıcının geri dönüşü ve WP-Cron, `GET /api/v1/payment/info` ile sunucudan kontrol başlatır. Sipariş, ödeme, oturum, tutar ve para birimi eşleşmelidir. Yalnızca `paid` ve `exact` sonucunda, beklenen ve alınan ham tutarlar da aynıysa WooCommerce ödemeyi tamamlar.
- İlk otomatik kontrol yaklaşık 90 saniye sonra başlar. Gerekirse iki dakika arayla toplam 20 kontrol planlanır. Düşük trafikli mağazalarda WP-Cron için sistem zamanlayıcısı kullanın. Bekleyen siparişte **Sipariş işlemleri → Gateway ödemesini doğrula** ile elle yeniden kontrol edebilirsiniz.
- Tek seferlik sabit tutarlı ürün siparişleri desteklenir. Abonelik, otomatik iade, kısmi ödeme birleştirme ve sonradan gerçekleşen zincir düzeltmelerini otomatik işleme bu sürümün kapsamı dışındadır. Eksik, fazla, süresi dolmuş veya iptal edilmiş işlemlerde Gateway kayıtlarını inceleyin. Siparişi yeniden oluşturmadan önce ilk adrese ödeme gelmediğini doğrulayın.
- WooCommerce stok bekletme süresini Gateway'in 30 dakikalık ödeme penceresi ve ağ onayı gecikmeleriyle uyumlu seçin. İptal edilmiş bir sipariş otomatik olarak tekrar açılmaz.

## Geliştirme

Bu klasörde `php tests/check.php` ve `node tests/blocks.cjs` çalıştırılabilir. Denetimler WordPress, WooCommerce ve ağ çağrılarını yerel olarak taklit eder. Canlı mağaza uyumluluğu ve gerçek fon aktarımı bu denetimlerle doğrulanmaz. Kurulum paketi yalnızca `gateway-crypto/` klasörünü içermelidir.

Kullanılan WooCommerce arayüzleri [ödeme geçidi API'si](https://developer.woocommerce.com/docs/features/payments/payment-gateway-api/), [Checkout Blocks entegrasyonu](https://developer.woocommerce.com/docs/block-development/extensible-blocks/cart-and-checkout-blocks/checkout-payment-methods/payment-method-integration/) ve [HPOS sipariş API'si](https://developer.woocommerce.com/docs/features/high-performance-order-storage/recipe-book/) belgelerinde açıklanmıştır.
