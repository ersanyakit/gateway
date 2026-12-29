# Kripto ödeme sistemleri ve Gateway ürün incelemesi

29 Aralık 2026 · İşletme entegrasyonu, ödeme güvenilirliği ve mutabakat

## Sonuç

Gateway'de çok zincirli ödeme, sabit yatırma adresi, bağış bağlantısı, parçalı ödeme, onay bekleme, blok geri alındığında düzeltme, muhasebe defteri ve bildirim kuyruğu zaten vardı. İncelemede en yüksek önceliği **aynı tahsilatı iki kez iade etme**, **eşzamanlı para çıkışlarıyla limit aşma**, **yanlış varlık bakiyesi gösterme** ve **ödemeyi hatalı durumla kapatma** risklerine verdik. Satıcının kendi geçmişini dışarı alması, ödenmemiş siparişi kapatması ve eksik bildirimleri bulup yeniden kuyruğa alması da günlük iş yükünü azaltabilecek somut iyileştirmelerdi.

İnceleme, altı ürünün herkese açık birincil belgelerine ve bu deponun koduna dayanıyor. Sağlayıcılarda hesap açılmadı, gerçek para gönderilmedi ve hizmet kesintisi, destek kalitesi veya toplam maliyet ölçülmedi. Aşağıdaki sınırlamalar belgelenmiş davranışların entegrasyona etkisini anlatıyor. Belgelerde yer almayan bir özellik hakkında yokluk varsayımı yapılmadı.

## Sağlayıcı bazında değerlendirme

### BTCPay Server

**Güçlü tarafı.** Ödeme talebi birden fazla faturayla karşılanabiliyor. Talep için son tarih ve kısmi ödeme tercihi tanımlanabiliyor. Her faturanın kendisine ait adresi ve ödeme anındaki kuru var. Fatura arama ve CSV dışa aktarımı muhasebe ekibinin işini kolaylaştırıyor. [Ödeme talepleri](https://docs.btcpayserver.org/PaymentRequests/) ve [faturalar](https://docs.btcpayserver.org/Invoices/)

**İşletme açısından bedeli.** Kendi sunucusunda çalıştıran ekip güncelleme, yedekleme, düğüm ve kullanıyorsa Lightning altyapısının işletimini üstleniyor. Uzun vadeli talepte her yeni faturanın kurunu ayrı izlemek gerekiyor. [Kurulum seçenekleri](https://docs.btcpayserver.org/deployment/deployment/)

**Gateway kararı.** Aynı oturumdaki parçalı ödemeleri toplayan mevcut `aggregate` kuralı korundu. CSV'ye tahsil edilen, eksik ve fazla miktarlar ayrı sütunlar olarak eklendi. Birden çok faturanın mahsup edildiği uzun ömürlü müşteri alacağı ve Lightning ayrı geliştirme gerektiriyor.

### BitPay

**Güçlü tarafı.** Fatura durumu ile eksik, fazla veya geç ödeme gibi istisnalar ayrılıyor. Ağda görülen ödeme daha sonra onaylanıyor ve son aşamaya ulaşıyor. Bazı fazla ödemeler için otomatik iade süreci sunuluyor. [Fatura durumları](https://developer.bitpay.com/docs/invoice-states)

**Entegrasyon riski.** BitPay'deki `paid` aşamasında işlem henüz onaylanmamış olabilir. İlk bildirimi kesin tahsilat sayan satıcı erken ürün teslim edebilir. Geç onay alabilen bir işlem için sabit zaman aşımı tek başına yeterli kanıt sağlamaz. [Fatura durumları](https://developer.bitpay.com/docs/invoice-states) ve [ödeme bildirimleri](https://developer.bitpay.com/docs/api-integrations-additional-information)

**Gateway kararı.** Bizde `paid` onay kapısından sonra oluşuyor. Ödeme bilgisi ve geçmişinde `payable`, `terminal`, `settlement_policy`, `confirmations_required` ve mevcutsa `confirmed_at` gösteriliyor. Kısmi tahsilatın devam edebilmesi ile teslimata uygunluk ayrı değerlendirilmeli. Sonradan gelebilecek zincir düzeltmeleri de izlenmeli.

### CoinGate

**Güçlü tarafı.** Oluşturma ve ödeme tarihi aralıklarıyla sipariş sorgulama, sıralama, sayfalama, ayrı onay ve iade durumları ile başarısız bildirimleri yeniden gönderme desteği var. [Sipariş sorgusu](https://developer.coingate.com/reference/list-orders), [durumlar](https://developer.coingate.com/reference/order-statuses) ve [bildirimler](https://developer.coingate.com/reference/api-callbacks)

**Entegrasyon riski.** Sipariş oluşturulduktan sonraki süreyle ödeme yöntemi seçildikten sonraki süre farklı. Bir bildirimin yeniden gönderilmesi de aynı iş olayının birden çok kez gelmesine yol açabiliyor. Muhasebe aktarımı tüm sayfaları işlemeli.

**Gateway kararı.** Geçmiş ve istatistikler ortak filtreleri kullanıyor. Tarih sınırları, aynı anda oluşturulan ödemelerde sıralama ve sayfa büyüklüğü tanımlandı. Satıcı teslimat geçmişini okuyabiliyor ve başarısız teslimatın tekrarını isteyebiliyor. Alıcı iş olayını `event_id` ile tekilleştirmeli.

### Coinbase Payment Acceptance

**Güçlü tarafı.** USDC ödemelerinde provizyon, sonradan tahsilat, provizyon iptali, iade ve olay takibi sunuluyor. Stok veya hizmet uygunluğu sonradan kesinleşen işletmeler için bu ayrım kullanışlı. [Ürün kapsamı](https://docs.cdp.coinbase.com/api-reference/payment-acceptance/overview) ve [ödeme bilgisi](https://docs.cdp.coinbase.com/api-reference/payment-acceptance/payments/get-payment)

**Entegrasyon riski.** Sağlayıcının desteklediği varlığa ve yetkilendirme modeline bağımlılık var. Provizyon iptalinin doğrudan zincire gönderilmiş bir ödemeye uygulanacağını varsaymak para kaybına neden olabilir.

**Gateway kararı.** İmzalı iptal, yalnızca ödeme kanıtı bulunmayan uygun oturumları kapatıyor. Zincir transferi geri alınmıyor. İade ayrı ve yönetici onaylı bir para çıkışı. Provizyon ve sonradan tahsilat için uygun bir ödeme kaynağı ile yetkilendirme modeli gerekiyor.

### NOWPayments

**Güçlü tarafı.** Abonelik planı, e-posta üzerinden yeni dönem ödeme isteği, bildirim ve kısmi ödeme sonrasında yönlendirme desteği bulunuyor. [Abonelik kılavuzu](https://nowpayments.io/blog/nowpayments-subscriptions-guide)

**Entegrasyon riski.** Bu e-posta akışında her yenilemede müşterinin ödeme yapması gerekiyor. Ağ, varlık, alt sınır ve ücretler sonucu etkileyebiliyor. Yanlış varlık gönderildiğinde beklenen tutara bakarak otomatik teslimat yapmak riskli. [Ödeme ve tutar koşulları](https://nowpayments.io/help)

**Gateway kararı.** Varlık kimliği zincirle birlikte doğrulanıyor. Base58 adreslerindeki harf farkları korunuyor. Dönemsel ödeme talebi için dönem başına tek sipariş, müşteri onayı, hatırlatma, iptal ve bildirim tercihleri henüz tasarlanmalı.

### Stripe Stablecoin Payments

**Güçlü tarafı.** Mevcut Stripe ödeme akışıyla cüzdan üzerinden stablecoin kabulü, USD bakiyesi, kısmi iade ve dönemsel ödeme desteği sunuluyor. [Stablecoin ödeme özellikleri](https://docs.stripe.com/payments/stablecoin-payments)

**İşletme açısından sınırı.** Desteklenen ağ, varlık, para birimi ve hesap uygunluğu sağlayıcıya bağlı. Belgelenen akışta manuel tahsilat ve kartlardaki itiraz mekanizması desteklenmiyor. İade ve müşteri desteği süreçlerini bu koşullara göre planlamak gerekiyor. [Desteklenen özellikler](https://docs.stripe.com/payments/stablecoin-payments)

**Gateway kararı.** Kısmi iadeler ödeme bazında kilit altında hesaplanıyor. Satıcının fiat bakiyesine otomatik dönüşüm için kur, ücret, likidite, karşı taraf ve mutabakat süreçleri gerekir. Bu sürüm banka hesabına ödeme veya kur garantisi sağlamıyor.

## Depoda saptanan sorunlar ve kontroller

| Öncelik | Sorun ve etkisi | Uygulanan kontrol | Kanıt |
| --- | --- | --- | --- |
| Kritik | EVM dışında çekim adresini küçük harfe çevirmek farklı adresleri aynı kabul edebiliyordu | Adres ve token eşleşmesi harfe duyarlı. Önceki EVM dışı kayıtlar doğrulama bekliyor. Aynı kural genel izinler için de geçerli | [Adres izin listesi testleri](../../repositories/outbound_whitelist_test.go) |
| Kritik | Eşzamanlı kısmi iadeler aynı kullanılabilir tutarı görebiliyordu | Ödeme satırı kilitleniyor. Bekleyen, sonuçlanmış ve yayını belirsiz iadeler hesaba katılıyor. Tutar, varlık ve gönderici yeniden doğrulanıyor | [İade testleri](../../repositories/refund_repo_test.go) |
| Kritik | Çekim ve iade eşzamanlı başlatıldığında toplam çıkış sınırı aşılabiliyordu | Satıcı, ağ ve varlık için ortak kilit altında oluşturma ve onay politikası yeniden değerlendiriliyor | [Ortak limit testleri](../../api/handlers/outbound_velocity_test.go) |
| Kritik | Büyük/küçük harf dönüşümü farklı Base58 varlıklarının bakiyelerini birleştirebiliyordu | Yeni kayıtlar özgün kimliği saklıyor. Eski kayıtlar varsa ilgili bakiye defterden hesaplanıyor. Bakım komutu eski özetleri yeniden kuruyor | [Defter testleri](../../repositories/ledger_repo_test.go) |
| Yüksek | Başarısız kaydı aynı anda tekrarlayan istekler birden çok kez işleme girebiliyordu | Anahtar satırı kilitleniyor. Oturum, teklif ve tekrar yanıtı birlikte kaydediliyor | [Anahtar testleri](../../repositories/idempotency_repo_test.go) ve [ödeme testleri](../../api/handlers/payment_history_test.go) |
| Yüksek | Ödeme onay beklerken iptal veya varlık değiştirme riski vardı | İzinli durumlar ve işlem kanıtı kontrol ediliyor. İptalde satıcı ve alan adı eşleşmesi aranıyor | [Ödeme deposu](../../repositories/payment_repo_test.go) |
| Yüksek | Eski zincir tablolarında otomatik kimlik ve beklenmeyen ağ değerleri bulunabiliyordu | Bitcoin kimliği 0 korunuyor. Üretim geçişi desteklenmeyen kimlikte duruyor. Şema doğrulaması kısıtları denetliyor | [Şema testleri](../../services/database/database_test.go) |
| Orta | Süre dolumu işçisi geciktiğinde geçmiş ve ödeme ekranı farklı durum gösterebiliyordu | Rapor, filtre ve istatistiklerde aynı geçerlilik kuralları uygulanıyor. Bağış bağlantıları ayrı ele alınıyor | [Rapor testleri](../../api/handlers/payment_history_test.go) |
| Yüksek | Eski kayıt akışı parolayı küçük harfe çeviriyordu. Eşzamanlı kayıtlar aynı e-postayı alabiliyordu | Parola tam eşleşmeyle kontrol ediliyor. Kayıt kilitleniyor. Belirsiz eski eşleşmeler otomatik seçilmiyor | [Giriş testleri](../../services/system/merchant_test.go) ve [kayıt testleri](../../repositories/merchant_registration_test.go) |
| Orta | Satıcı API üzerinden tekrar kullanılabilir ödeme bağlantısını kapatamıyordu | Alan adı bazında listeleme ve devre dışı bırakma eklendi. Daha önce açılan ödeme oturumları korunuyor | [Bağlantı testleri](../../api/handlers/v1_payment_links_test.go) |
| Orta | Bildirim hatalarının incelenmesi operatöre bağlıydı | Satıcıya sınırlı teslimat bilgisi ve imzalı tekrar isteği verildi. Eşzamanlı tekrarlar tekilleştiriliyor | [Bildirim testleri](../../api/handlers/v1_webhook_test.go) |

## Sonraki kararlar ve kabul ölçütleri

1. **Canlı kullanımdan önce** üretime benzer veriyle yedekten dönüş ve bakiye mutabakatı yapılmalı. Eski süreçler durdurulup [bakım adımları](../production-migration-discipline.md) uygulanmalı. İmzalayıcı, sağlayıcı arızası, yeniden örgütlenme ve operatör yetkileri [canlıya geçiş kontrolleri](../controlled-launch-readiness.md) kapsamında doğrulanmalı.
2. **Birden fazla göndericinin katıldığı ödemeler** için kaynak başına iade dağıtımı ve yönetici incelemesi tasarlanmalı. Her kaynağa dönen toplam, o kaynaktan kesinleşen tutarı aşmamalı. Belirsiz durumda otomatik transfer başlatılmamalı.
3. **Abonelik ve taksitli alacak** için müşteri onayı, program, dönem faturası, tekrar önleme, iptal ve gecikme davranışları birlikte tanımlanmalı. Bir görevin tekrarı ikinci dönem faturası oluşturmamalı.
4. **Fiat dönüşümü, provizyon ve Lightning** için ayrı iş modeli ve altyapı kararı gerekir. Sağlayıcı sözleşmesi, likidite, maliyet ve uygunluk doğrulanmadan bu özellikler satış taahhüdüne girmemeli.

[Entegrasyon kılavuzu](../integration-guide.md) istek biçimlerini ve [OpenAPI belgesi](../swagger.yaml) alan sözleşmelerini içerir.
