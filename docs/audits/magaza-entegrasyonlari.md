# Mağazada kripto ödeme kabulü ve entegrasyon seçenekleri

29 Aralık 2026 · WordPress, WooCommerce, Shopify ve özel mağazalar

**Gateway ile bugün kod yazmadan ödeme bağlantısı paylaşılabilir.** Bir mağazanın sepet tutarını alıp doğru siparişi otomatik güncellemek için ise mağaza sunucusunun Gateway API’sine bağlanması gerekir. Bu depoda kurulabilir bir WooCommerce eklentisi veya onaylı bir Shopify ödeme uygulaması bulunmuyor. İlk eklenti adayı olarak WooCommerce’i öneriyoruz. Gateway’in mevcut sipariş ve bildirim akışı kullanılabilir. Shopify için başvuru ve onay takvimi ayrıca ele alınmalı.

Bu inceleme, [ödeme sistemleri karşılaştırmasını](kripto-odeme-karsilastirmasi.md) mağaza kurulumu ve satış sonrası iş yükü açısından tamamlıyor. Sağlayıcıların resmî belgeleri ile bu depodaki panel, API ve testler incelendi. Sağlayıcılarda hesap açılmadı, eklentiler kurulmadı ve gerçek tahsilat yapılmadı. Ücretler inceleme tarihindeki yayımlanmış koşullardır. Ülke, sözleşme ve hacme göre uygulanacak fiyat doğrulanmalıdır.

## Satıcı hangi yolu seçmeli?

| Satış biçimi | Gateway’de izlenecek yol | Satıcının takip edeceği konu |
| --- | --- | --- |
| Tek müşteriye özel sipariş | [Panelden](../../views/dealer/dashboard.html) sipariş numarası, tutar ve para birimiyle tek ödeme oturumu açıp müşteriye bağlantıyı gönderin. | Sipariş numarasını ve tahsilatı panelden eşleştirin. |
| Sabit fiyatlı ürün veya bağış | [Tekrar kullanılabilir bağlantı](../integration-guide.md#create-a-reusable-payment-link) oluşturup mesajda veya sitede paylaşın. Bağışta tutarı müşteri belirler. | [Her açılışta ayrı sipariş kimliği üretilir](../../api/handlers/dealer.go). Bağlantının kendisi müşteri veya sepet kimliğini kanıtlamaz. Bağlantıyı kapatmak [önceden açılmış oturumları iptal etmez](../../api/handlers/v1_payment_links_test.go). |
| Sepet, kargo, indirim ve stok içeren satış | Mağaza sunucusu nihai tutarla [siparişe özel ödeme oluşturur](../integration-guide.md#create-hosted-payment) ve müşteriyi `checkout_url` adresine yönlendirir. | Siparişle ödeme kaydını eşleştirin. Teslimattan önce [imzalı bildirimi doğrulayın](../integration-guide.md#webhook-verification-example) veya [sunucudan durumu sorgulayın](../integration-guide.md#query-payment). |

## Platforma göre kurulum ve sınırlar

### WordPress sayfasında ödeme düğmesi

WordPress düzenleyicisinde **Düğmeler (Buttons)** bloğunu ekleyin. Tek düğmeyi seçin, metnini yazın ve bağlantı simgesinden Gateway’in herkese açık ürün bağlantısını ekleyin. Yayınlamadan önce açılan sayfadaki satıcı, ürün ve tutarı kontrol edin. Bu işlem için sayfaya API anahtarı, imzalama sırrı veya özel betik eklenmez. [WordPress’in düğme ve bağlantı kılavuzu](https://wordpress.org/documentation/article/buttons-block/)

Bu yöntem katalog sayfası ve bağış çağrısına uygundur. WordPress düğmesi WooCommerce sepetindeki kuponu, kargoyu veya vergiyi okuyamaz. Mevcut mağaza siparişini kendiliğinden kapatmaz.

### WooCommerce için iki ödeme ekranı

| Ekran | Hazır eklentinin sağlaması gereken işlev |
| --- | --- |
| Klasik ödeme ekranı (Classic) | [Payment Gateway API](https://developer.woocommerce.com/docs/features/payments/payment-gateway-api/) ile sunucuda ödeme yöntemini tanımlamak, `process_payment($order_id)` içinde güncel sipariş tutarını kullanmak ve ödeme sayfasına yönlendirmek. Sağlayıcı doğrulamasından sonra `payment_complete()` çağrısıyla stok ve sipariş durumunu WooCommerce’e bırakmak. |
| Blok tabanlı ödeme ekranı (Checkout Block) | [Blok entegrasyonu](https://developer.woocommerce.com/docs/block-development/extensible-blocks/cart-and-checkout-blocks/checkout-payment-methods/payment-method-integration/) için sunucuda `AbstractPaymentMethodType`, tarayıcıda `registerPaymentMethod` ile yöntemi kaydetmek. İki ekran da aynı sunucu tarafı ödeme işlemini kullanabilir. |

Klasik ekranda çalışan bir yönlendirme, blok ekranında yöntemin görüneceğini kanıtlamaz. Eklentiyi yayımlamadan önce iki ekranda da kurulum, ödeme, kesinti sonrası durum sorgusu ve iade sonuçları sınanmalı. Bugün bu adımlar mağazaya özel geliştirme gerektiriyor.

### Shopify’da ödeme yöntemi olarak görünmek

Satıcı, mağazasına açık sağlayıcıları [Shopify ödeme ayarlarından](https://help.shopify.com/en/manual/payments/additional-payment-methods/cryptocurrency) kontrol edebilir. Üçüncü taraf sağlayıcı kullanımında mağaza planına göre ek ücret doğabilir. Shopify bu akıştaki kripto iadelerinin sağlayıcı üzerinden elle yapılmasını tarif ediyor.

Shopify, [ödeme adımını atlatan uygulamaları yasaklıyor](https://shopify.dev/docs/apps/launch/shopify-app-store/app-store-requirements). Müşteriyi haricî ödeme sayfasına yönlendiren resmî yol, [onaylı iş ortağının ödeme uzantısıdır](https://shopify.dev/docs/apps/build/payments). Bu nedenle mağaza temasına haricî bir düğme ekleyerek Shopify ödemesini atlatma yöntemi önerilmemeli.

[Başvuru sayfası](https://shopify.dev/docs/apps/build/payments/payments-extension-review) inceleme tarihinde yeni iş ortağı başvurularının 1 Mart 2027’ye kadar durdurulduğunu ve erişimin davetle verildiğini bildiriyor. O tarihte başvuru durumu yeniden kontrol edilmeli. İş ortağı ve uygulama ayrı incelemelerden geçiyor. [Gelir paylaşımı sözleşmesi, tahsilat, iade ve test işlemleri](https://shopify.dev/docs/apps/build/payments/requirements) de ürün planına dahil edilmeli.

## Sağlayıcılar mağaza ekibinin hangi işini üstleniyor?

### NOWPayments

[Bağlantı, QR, düğme ve sayfaya gömülen ödeme penceresi](https://nowpayments.io/help/about-nowpayments/how-to-start/i-want-to-integrate-nowpayments) mağazaya farklı satış kanalları açıyor. Satıcı [WooCommerce eklentisini](https://nowpayments.io/woocommerce-plugin) API anahtarı ve bildirim sırrıyla kurabiliyor. [Ücret açıklamasında](https://nowpayments.io/help/about-nowpayments/about/what-are-your-fees) dönüşümsüz ödeme için %1, dönüşümlü, sabit kurlu veya ücreti müşteriye aktaran ödeme için %1,5 belirtiliyor. Ağ ücretleri ayrıca değişiyor.

**Gateway’de** bağlantı ve QR ile ödeme var. Sayfa içinde çalışan hazır ödeme bileşeni ve WooCommerce kurulum ekranı eksik. Satıcı için ayrıca hizmet bedelini, ağ masrafını ve eline geçecek tutarı ayrı gösteren bir örnek yararlı olur. Bu depodan ticari komisyon oranı çıkarılamaz.

### CoinGate

[WooCommerce eklentisi](https://coingate.com/plugins/woocommerce) sipariş durumlarını eşliyor ve test ortamı sunuyor. [Ödeme talepleri](https://coingate.com/billing) bağlantı veya e-postayla paylaşılabiliyor, dönemsel gönderim planlanabiliyor. [Standart tarifede](https://coingate.com/pricing) tahsilat %1, kripto ve SEPA çekim alt sınırı 50 avro. Küçük tutarlı satışlarda nakde erişim planlanmalı. [Eksik ödeme toleransı](https://support.coingate.com/hc/en-us/articles/4402498932114-My-shoppers-keep-underpaying-small-amounts-What-can-I-do) açıldığında farkı işletme karşılıyor ve komisyon tam sipariş bedelinden hesaplanıyor.

**Gateway’de** [parçalı ödemeleri toplamak](../integration-guide.md#create-hosted-payment) mümkün. Satıcının eksik tutarı üstlenerek siparişi otomatik kapatması ayrı bir karar. Mevcut API ile çalışan mağazada eksik ödemeyi incelemeye ayırmak gerekir. Hazır durum eşlemesi ve planlı e-posta gönderimi için ayrıca geliştirme gerekiyor.

### BitPay

[Kalemli ödeme talebi](https://developer.bitpay.com/docs/email-billing) e-postayla veya bağlantıyla gönderilebiliyor. [WordPress için WooCommerce eklentisi](https://developer.bitpay.com/docs/woocommerce) panelden iade ve mağaza günlükleriyle sorun takibi sağlıyor. [Hacme bağlı tarifede](https://www.bitpay.com/pricing) işlem başına %1–2 yanında 0,25 ABD doları sabit bedel var. Yüksek riskli sektörlerde ücret artabiliyor. Örneğin %2 kademesinde 10 dolarlık siparişin işlem ücreti 0,45 dolar, yani %4,5. [İade ağ ücretini](https://support.bitpay.com/hc/en-us/articles/203324073-What-fees-will-I-pay-to-use-BitPay-for-payment-processing) kimin ödediği iade nedenine göre değişiyor.

**Gateway’de** [iade talebi](../integration-guide.md#create-refund-request) yönetici onayı ve zincir sonucuyla ilerliyor. Mağazadaki destek ekibine talep numarası, bekleme nedeni ve sonuç gösterilmeli. Talep açıldığı anda siparişi iade edilmiş göstermek yanlış olur. Sepet kalemleri ile iade kayıtlarının mağazada eşlenmesi özel entegrasyona kalıyor.

### BTCPay Server

[HTML ödeme düğmesi ve tarayıcı tabanlı satış noktası](https://docs.btcpayserver.org/Apps/) küçük işletmeye hazır satış ekranları sağlıyor. [WooCommerce V2 kılavuzu](https://docs.btcpayserver.org/WooCommerce/) otomatik bildirim kurulumu, sipariş eşlemesi ve bildirimin ulaştığı hâlde ödeme doğrulamasının başarısız olduğu durumları açıklıyor. WordPress sunucusunun bildirimleri engellemesi siparişi bekletebiliyor. [Yazılım işlem komisyonu almıyor](https://docs.btcpayserver.org/BTCPayVsOthers/). Ağ masrafları ve kendi sunucusunu işleten mağazanın altyapı maliyeti ayrıca hesaba katılmalı.

**Gateway’de** [bildirimlerin teslim geçmişi ve yeniden kuyruklama](../integration-guide.md#delivery-diagnostics-and-replay) var. Mağaza tarafında otomatik eşleştirme, kurulum doğrulaması ve sipariş notuna hata nedeni yazan eklenti eksik. Destek ekibinin bildirimin ulaşıp ulaşmadığını ve siparişin güncellenip güncellenmediğini ayrı ayrı görebilmesi önemli.

### Stripe Stablecoin Payments

Uygun işletmeler [Stripe panelinden Payment Links, Invoicing ve Checkout için stablecoin ödemelerini](https://docs.stripe.com/payments/stablecoin-payments) etkinleştirebiliyor. Mevcut ödeme sayfasında yeni bir seçenek sunuluyor, müşteri cüzdanını Stripe’ın yönlendirdiği sayfada bağlıyor. İşletmenin bulunduğu ülke ve hesap uygunluğu belirleyici. Belgede işlem başına sınır 10.000 ABD doları. İade müşterinin ödeme yaptığı cüzdana stablecoin olarak dönüyor. Maliyet için [ülkeye göre Stripe tarifesi](https://stripe.com/payments/pricing) ve hesap koşulları kontrol edilmeli.

**Gateway’de** satıcı fiyatı USD olarak belirleyip müşteriye kripto ödeme sayfası açabiliyor. Fiyatın USD ile ifade edilmesi banka hesabına dolar aktarımı sağlamıyor. Kart ve stablecoin seçeneklerini aynı mağaza ekranında yönetmek isteyen ekip, kendi ödeme yöntemlerini birlikte sunacak entegrasyonu geliştirmeli.

### Coinbase Payment Acceptance

[Payment Acceptance](https://docs.cdp.coinbase.com/payments/payment-acceptance/overview) pazar yerlerine ve ödeme hizmeti sağlayıcılarına gömülü ödeme ekranı, kısmi tahsilat ve ücret paylaşımı sunuyor. Örneğin mağaza, stok teyidinden sonra provizyonun yalnızca gönderilecek ürünlere karşılık gelen kısmını tahsil edebilir. Kurumsal katılım için Coinbase ekibiyle çalışılması ve ticari koşulların belirlenmesi gerekiyor.

**Gateway’de** doğrudan zincir ödemesi alan mağaza stoğu ödeme öncesinde ayırmalı. [Ödenmemiş oturumu kapatma](../integration-guide.md#cancel-an-unpaid-payment) ile kesinleşmiş tahsilatın iadesi farklı işlemler. Satıcılar arası ücret bölüşümü ve provizyona bağlı kısmi tahsilat için ayrı bir ürün tasarımı gerekiyor.

### Coinbase Business Checkouts ve test ortamı

[Business Checkouts API](https://docs.cdp.coinbase.com/coinbase-business/checkout-apis/overview) doğrudan satış yapan işletmeye her işlem için tek kullanımlık bir URL verir. Siparişle ödeme kimliği eşlenir, sonuç bildirimden veya sorgudan alınır. Coinbase Business hesabı gerekir. Geçerli ücret ödeme bağlantısı oluşturma ekranında gösterilir.

[Checkouts test ortamı](https://docs.cdp.coinbase.com/coinbase-business/checkout-apis/sandbox) ayrı API yolunu, test etiketi taşıyan bildirimleri ve Base Sepolia üzerinde test USDC’sini kullanıyor. İşlemler gerçek işletme bakiyesine geçmiyor. Bu belge Business Checkouts’a ait. Payment Acceptance erişimi veya test koşulları buradan çıkarılamaz.

**Gateway’de** satıcının [webhook denemesi ve yöneticinin test işlemleri](../../api/routes/routes.go) ile [desteklenen test ağları](../../README.md#supported-networks-and-assets) var. Satıcının kendi başına kullanabileceği, üretimden ayrılmış uçtan uca bir ödeme deneme ortamı belgelenmiyor. Yönetici testi, üretim bakiyesinden yalıtım garantisi vermez.

## İlk mağaza entegrasyonu nasıl kabul edilmeli?

WooCommerce eklentisi için aşağıdaki senaryolar hem klasik hem blok tabanlı ödeme ekranında sınanmalı. Bunlar önerilen kabul ölçütleridir. Mevcut Gateway testleri mağaza tarafındaki davranışı doğrulamıyor.

| Deneme | Kabul ölçütü |
| --- | --- |
| Müşteri ödeme düğmesine iki kez basar veya ilk yanıt kaybolur. | Aynı sipariş denemesi aynı `Idempotency-Key` ve istek içeriğiyle sürdürülür. İkinci tahsilat açılmaz. |
| Müşteri ödeme yapmadan dönüş sayfasına ulaşır veya ödeme sonrasında tarayıcıyı kapatır. | Sunucu sonucu bağımsız doğrular. Tutar, para birimi, seçilen ağ ve varlık ile sipariş eşleşmeden ürün teslim edilmez. |
| Müşteri ödemeyi beklerken mağaza toplamı değişir, eksik veya fazla ödeme gelir. | Sipariş incelemeye alınır. Stok ve dijital teslimat otomatik ilerlemez. |
| Bildirim gecikir veya aynı olay yeniden gönderilir. | [Olay kimliğiyle tekilleştirme](../integration-guide.md#idempotency-rules) uygulanır. Stok tek kez azalır. Sonradan gelen zincir düzeltmesi ayrı olay olarak işlenir. |
| Kısmi iade reddedilir veya zincirde bekler. | Sipariş notunda talep ve sonucu ayrı izlenir. Yalnızca kesinleşen tutar iade toplamına girer. |
| Satıcı test siparişi ve iade oluşturur. | Test kayıtları gerçek bakiye, stok, sevkiyat ve muhasebe sistemlerine yansımaz. Canlı kullanım ayrıca [üretime geçiş kontrollerine](../controlled-launch-readiness.md) bağlıdır. |
