# Gateway özellikleri ve sınırları

Sitede Türkçe için adreslere `?lang=tr`, İngilizce için `?lang=en` ekleyebilirsiniz. Ürün sayfaları kurulum araçlarını ve kullanım örneklerini bir araya getirir. Ana ağda para hareketi için imzalama, ağ sağlığı, yetkilendirme ve mutabakat kontrolleri ayrıca tamamlanmalıdır.

## Ödeme alma

| Sayfa | Kullanabileceğiniz özellik | Sınır |
| --- | --- | --- |
| `/products/payment-links`, `/products/donations` | Panelden veya API’den sabit tutarlı ürün ya da tutarı bağışçının seçtiği bağlantı oluşturun. Her ziyaretçi ayrı ödeme oturumu açar. | Bağlantıyı devre dışı bırakmak önceki oturumları iptal etmez. |
| `/products/invoices`, `/products/api` | Sipariş başına imzalı `POST /api/v1/payment/create` isteği gönderin. Ödeme sayfasını ve sipariş özetini paylaşın. | Özet resmî vergi faturası değildir. Sepet tutarını mağazanız hesaplar. |
| `/products/payment-button`, `/products/widget`, `/products/pos` | Mevcut bağlantıdan HTML düğmesi, gömülebilir kart veya kasada gösterilecek QR kodu üretin. | Ödeme Gateway sayfasında açılır. Araçlar sepeti, stoku veya fiziksel kart terminalini yönetmez. |
| `/products/plugins` | [WooCommerce eklentisini](../integrations/woocommerce/README.md) klasik ödeme ekranı veya Ödeme bloğu için kurun. ZIP paketi `/downloads/gateway-crypto.zip` adresindedir. | Tek seferlik siparişleri destekler. Otomatik iade ve abonelik tahsilatı yoktur. Shopify için hazır ödeme uygulaması sunulmaz. |
| `/products/white-label` | Kendi sepetinizi ve sonuç sayfanızı API’ye bağlayın. `/api/v1/payment/white-label` aynı ödeme oluşturma akışını kullanır. | Tüm ödeme ekranını kendi alan adınızda barındırma hizmeti içermez. |
| `/products/subscriptions` | Yenileme tarihini takviminize eklemek için `.ics` dosyası indirin. | İşletme dönemleri takip eder, müşteri her ödemeyi onaylar. Otomatik cüzdan çekimi yoktur. |
| `/products/fiat`, `/funds/off-ramp` | Desteklenen fiyat para birimlerini `GET /api/v1/common/fiat-currencies` ile kontrol edin. Müşteri ödemeyi kripto varlıkla yapar. | Kartla tahsilat, bankadan ödeme ve banka hesabına doğrudan transfer yoktur. |

WooCommerce için mağazaya ayrı alan adı açın ve `payment:create` ile `read` yetkilerini verin. Webhook adresini Gateway paneline kaydedip bildirimleri etkinleştirin. Eklenti `GET /api/v1/payment/info` ile siparişi, oturumu, tutarı ve para birimini doğrular. Ödemenin tamamlanması için `paid` ve `exact` sonuçlarıyla birlikte beklenen ve alınan ham tutarlar eşleşmelidir. Müşterinin mağazaya dönmesi tek başına teslimat onayı vermez. Özel uygulamalar için [entegrasyon kılavuzunu](integration-guide.md) izleyin.

## Fonlar, destek ve rehberler

| Sayfa | Kapsam |
| --- | --- |
| `/funds/mass-payouts`, `/funds/partner-payouts` | Her alıcı için ayrı `POST /api/v1/payout/create` talebi ve ayrı takip gerekir. Tek istekte toplu ödeme API’si veya haricî sıfır ücretli ortak ağı yoktur. |
| `/funds/custody`, `/funds/customer-operations` | Hazine ve müşteri işlemleri ekranlarında bakiyeleri, siparişleri ve talepleri inceleyin. Transfer ve iadeler ilgili yetki, imza ve onay adımlarına bağlıdır. |
| `/currencies`, `/currencies/stablecoins` | Kayıtlı etkin varlık ve ağ eşleşmelerini listeler. İkinci sayfa USDT ve USDC ile sınırlıdır. Siparişteki son seçenekleri ödeme ekranından doğrulayın. |
| `/pricing`, `/affiliate`, `/currencies/listing` | Fiyat sayfası yöneticinin belirlediği ödeme, çekim ve iade komisyonlarını gösterir ve net tutarı hesaplar. Ortaklık ve listeleme formları inceleme talebi açar. Ortaklara otomatik hakediş veya token listeleme sağlamaz. |
| `/help/status`, `/help/contact` | Ödeme bağlantısı veya takip koduyla ilgili oturumu açın. İletişim formu, yönetici ve operatörlerin `/admin/support` üzerinden inceleyebildiği bir kayıt oluşturur. Mesaja anahtar, parola veya kurtarma sözcükleri eklemeyin. |
| `/solutions`, `/help/guides`, `/help/support`, `/blog` | Sektör sayfaları ve rehberler mevcut araçların kullanımını açıklar. Bir sektörün listelenmesi hizmet onayı, lisans, kimlik veya yaş doğrulama, dolandırıcılık taraması ya da otomatik risk değerlendirmesi sağlamaz. |

Kapsamı doğrulamak için [ürün tanımlarına](../api/handlers/product_catalog.go), [sektör örneklerine](../api/handlers/solution_catalog.go), [sayfa araçlarına](../views/assets/catalog-tool.js) ve [uygulama rotalarına](../api/routes/routes.go) bakın.
