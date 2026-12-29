package handlers

func industryPages() []catalogPage {
	return []catalogPage{
		{
			Path: "/solutions/ecommerce", Illustration: "crypto-checkout",
			Title: bilingual{"E-ticaret için kripto ödemeleri", "Crypto checkout for online stores"},
			Summary: bilingual{
				"Her sepet için ayrı bir ödeme sayfası açın. Sipariş numarasıyla ödemenin durumunu izleyin ve eksik ya da fazla gelen tutarları kargoya vermeden önce inceleyin.",
				"Give each cart its own checkout. Track payment by order number and review any shortfall or overpayment before shipping.",
			},
			Action: bilingual{"Sepeti ödeme sayfasına bağlayın", "Connect your cart to checkout"},
			Steps: []bilingual{
				{"İndirim, vergi ve kargo dahil son tutarı mağazanızın sunucusunda hesaplayın.", "Calculate the final total on your store server, including discounts, taxes and shipping."},
				{"Sipariş numarası, tutar ve para birimiyle API üzerinden ödeme oluşturun. Müşteriyi dönen bağlantıya yönlendirin.", "Create a payment through the API with the order number, total and currency. Send the customer to the returned checkout URL."},
				{"Kargoyu hazırlamadan önce sunucunuzdan ödeme durumunu sorgulayın. Durum paid olduğunda tutar ve para birimini siparişle karşılaştırın.", "Check the payment from your server before packing. When the status is paid, match the amount and currency to the order."},
			},
			Related: []string{"/products/api", "/products/plugins", "/products/payment-links"},
		},
		{
			Path: "/solutions/casinos", Illustration: "support",
			Title: bilingual{"Casinolar için hizmet kapsamı", "Service eligibility for casinos"},
			Summary: bilingual{
				"Gateway bir casino hesabının lisansını, oyuncunun yaşını veya bulunduğu bölgeyi doğrulamaz. Bu sayfa bahis ya da kazanç ödemelerinin kabul edildiği anlamına gelmez.",
				"Gateway does not verify a casino’s license, a player’s age or their location. This page does not establish eligibility for wagers or winnings.",
			},
			Action: bilingual{"Hizmet uygunluğunu önceden kontrol edin", "Check eligibility before integration"},
			Steps: []bilingual{
				{"Faaliyet gösterdiğiniz bölgeleri ve sunduğunuz hizmetleri uyum ekibinizle değerlendirin.", "Review the regions you operate in and the services you offer with your compliance team."},
				{"Yaş, konum ve oyuncu koruma kontrollerini hangi sistemlerin yürüttüğünü belgeleyin.", "Document which systems handle age checks, location checks and player protection."},
				{"Kişisel oyuncu verisi paylaşmadan kullanım amacınızı destek ekibine iletin. Uygunluk netleşmeden canlı işlemleri açmayın.", "Describe your use case to support without sharing player data. Keep live transactions disabled until eligibility is clear."},
			},
			Related: []string{"/help/contact", "/help/support"},
		},
		{
			Path: "/solutions/gaming", Illustration: "confirmations",
			Title: bilingual{"Oyun içi satın alımlar", "In-game purchases"},
			Summary: bilingual{
				"Oyun içi bir paketi doğru oyuncuya teslim etmek için ödeme ile siparişi eşleştirin. Envanteri ve teslimat kaydını oyun sunucunuz yönetir.",
				"Match each payment to a game order so the right player receives the item. Your game server manages inventory and delivery records.",
			},
			Action: bilingual{"Oyuncuya paketi bir kez teslim edin", "Deliver each purchase once"},
			Steps: []bilingual{
				{"Oyuncu, sunucu ve paket bilgilerini kendi sisteminizde tek bir sipariş numarasına bağlayın.", "Link the player, game server and item bundle to one order number in your system."},
				{"Ödeme sayfasını bu numarayla açın. İmzalı bildirim geldiğinde imzayı ve sipariş tutarını doğrulayın.", "Open checkout with that order number. When the webhook arrives, verify its signature and check the purchase amount."},
				{"Ödeme tamamlandığında paketi verin. Aynı bildirim yeniden gelirse ikinci kez ürün vermemek için teslimatı siparişe kaydedin.", "Grant the bundle once payment is complete. Record delivery against the order so a retried notification cannot grant it twice."},
			},
			Related: []string{"/products/api", "/products/payment-button", "/help/guides"},
		},
		{
			Path: "/solutions/adult", Illustration: "vault",
			Title: bilingual{"Yetişkin platformları için uygunluk", "Eligibility for adult platforms"},
			Summary: bilingual{
				"İçerik denetimi, yaş doğrulaması ve rıza kayıtları platformun sorumluluğundadır. Gateway bu kontrolleri sağlamaz ve her içerik türü için hizmet sunmayı taahhüt etmez.",
				"Your platform manages content moderation, age verification and consent records. Gateway does not perform these checks or guarantee service for every content category.",
			},
			Action: bilingual{"Platformunuzu uygunluk açısından değerlendirin", "Review your platform’s eligibility"},
			Steps: []bilingual{
				{"İçerik türlerini ve kullanıcıların erişebildiği bölgeleri listeleyin.", "List the content categories and regions where users can access your service."},
				{"Yaş ve rıza doğrulamasını, içerik şikâyetlerini ve kaldırma taleplerini nasıl yönettiğinizi inceleyin.", "Review how you verify age and consent and handle content complaints and removal requests."},
				{"Destek ekibine yalnızca iş modelinizi anlatın. İçerik veya kimlik belgesi göndermeyin. Hizmet uygunluğu belirsizse canlı ödeme almayın.", "Describe your business model to support without sending content or identity documents. Keep live payments off if eligibility is unclear."},
			},
			Related: []string{"/help/contact", "/help/support"},
		},
		{
			Path: "/solutions/trading", Illustration: "networks",
			Title: bilingual{"Alım satım platformları için kapsam", "Scope for trading platforms"},
			Summary: bilingual{
				"Gateway ödeme durumunu ve ağ onaylarını izler. Alım satım emri yürütmez, müşteri bakiyelerini farklı varlıklara çevirmez ve yatırım hesabı açmaz.",
				"Gateway tracks payments and network confirmations. It does not execute trades, convert customer balances or open investment accounts.",
			},
			Action: bilingual{"Ödeme ve alım satım işlevlerini ayırın", "Separate payments from trading"},
			Steps: []bilingual{
				{"Yazılım aboneliği gibi hizmet bedellerini müşteri fonu kabulünden ayrı değerlendirin.", "Evaluate service fees such as software subscriptions separately from receiving customer funds."},
				{"Hangi işlemlerin saklama veya dönüşüm gerektirdiğini belirleyin. Bir fiyat bilgisini işlem emri olarak kullanmayın.", "Identify any activities that require custody or conversion. Do not treat a price quote as a trade order."},
				{"Hedef bölgeleri ve kullanım amacınızı destek ekibiyle görüşün. Kapsam netleşene kadar canlı bağlantıyı kapalı tutun.", "Discuss your intended use and regions with support. Keep the live integration disabled until the scope is clear."},
			},
			Related: []string{"/help/contact", "/funds/custody", "/funds/off-ramp"},
		},
		{
			Path: "/solutions/token-sales", Illustration: "networks",
			Title: bilingual{"Token satışlarında hizmet sınırları", "Service limits for token sales"},
			Summary: bilingual{
				"Bir varlığın ödeme ekranında görünmesi, yeni bir token satışının desteklendiği anlamına gelmez. Gateway token çıkarmaz, yatırımcı uygunluğunu doğrulamaz veya token dağıtmaz.",
				"An asset listed at checkout does not imply support for a new token sale. Gateway does not issue tokens, verify investor eligibility or distribute allocations.",
			},
			Action: bilingual{"Gereken hizmetleri ayrı ayrı değerlendirin", "Review each service you need"},
			Steps: []bilingual{
				{"Ödeme takibi, katılımcı doğrulaması ve token dağıtımı için ayrı gereksinimler belirleyin.", "List separate requirements for payment tracking, participant verification and token distribution."},
				{"Projenizin ve hedef bölgelerin uygunluğunu yetkin bir danışmanla değerlendirin.", "Review your project and target regions with a qualified adviser."},
				{"Destek ekibinden hizmet kapsamını teyit edin. Açıkça desteklenmeyen bir satış için ödeme bağlantısı yayımlamayın.", "Confirm the service scope with support. Do not publish a payment link for a sale that lacks explicit support."},
			},
			Related: []string{"/help/contact", "/help/guides"},
		},
		{
			Path: "/solutions/marketplaces", Illustration: "gateway",
			Title: bilingual{"Pazar yerinde sipariş takibi", "Marketplace order tracking"},
			Summary: bilingual{
				"Tek sepetteki ürünleri aynı ödeme kaydıyla eşleştirin. Satıcı paylarını pazar yeriniz hesaplar. Gateway ödemeyi satıcılar arasında otomatik bölmez.",
				"Match items in a shared cart to one payment record. Your marketplace calculates seller shares. Gateway does not automatically split a payment among sellers.",
			},
			Action: bilingual{"Siparişi satıcı kayıtlarıyla eşleştirin", "Reconcile orders with seller records"},
			Steps: []bilingual{
				{"Ürünleri, satıcı kodlarını ve komisyonları kendi sipariş kaydınızda saklayın.", "Keep items, seller references and commissions in your order record."},
				{"Toplam sepet tutarı için bir ödeme oluşturun ve ödeme kimliğini siparişe kaydedin.", "Create one payment for the cart total and save the payment ID with the order."},
				{"Onaylanan tutarı siparişle karşılaştırın. İptal ve iadeleri ilgili satıcının hesabına ayrıca yansıtın.", "Match the confirmed amount to the order. Apply cancellations and refunds to the relevant seller’s account separately."},
			},
			Related: []string{"/products/api", "/funds/partner-payouts", "/funds/customer-operations"},
		},
		{
			Path: "/solutions/saas", Illustration: "webhook",
			Title: bilingual{"SaaS aboneliklerini yenileyin", "Renew SaaS subscriptions"},
			Summary: bilingual{
				"Her abonelik dönemi için ayrı bir ödeme isteyin. Yenileme tarihlerini uygulamanız takip eder ve müşteri her ödemeyi kendi cüzdanında onaylar.",
				"Request a separate payment for each billing period. Your application tracks renewal dates, and customers approve each payment in their wallets.",
			},
			Action: bilingual{"Yenilemeyi doğru döneme işleyin", "Apply a renewal to the right period"},
			Steps: []bilingual{
				{"Abonelik numarası ve dönemden benzersiz bir sipariş kodu oluşturun.", "Build a unique order reference from the subscription ID and billing period."},
				{"Yenileme zamanı geldiğinde o dönemin ücretini içeren ödeme bağlantısını müşteriye gönderin.", "When renewal is due, send a checkout link for that period’s fee."},
				{"Ödemeyi doğruladıktan sonra erişim süresini bir dönem uzatın. Tekrarlanan bildirimlerde aynı dönemi yeniden eklemeyin.", "After verifying payment, extend access by one period. Ignore repeat notifications for a period you already credited."},
			},
			Related: []string{"/products/subscriptions", "/products/api", "/products/invoices"},
		},
		{
			Path: "/solutions/individuals", Illustration: "payment-link",
			Title: bilingual{"Serbest çalışanlar için ödeme linki", "Payment links for freelancers"},
			Summary: bilingual{
				"Uygun bir işletme hesabıyla, mağaza kurmadan müşterinize sabit tutarlı bir link gönderebilirsiniz. Ödeme özetinden ayrı olarak gerekli fatura veya makbuzu siz düzenlersiniz.",
				"With an eligible merchant account, you can send a fixed-price link without building a storefront. Issue any required invoice or receipt separately from the payment summary.",
			},
			Action: bilingual{"İş teslimini ödemeyle eşleştirin", "Match payment to a project milestone"},
			Steps: []bilingual{
				{"İşletme panelinde alan adı ve bildirim ayarlarını tamamlayın.", "Set up your domain and notifications in the merchant dashboard."},
				{"Anlaştığınız iş aşaması için bir ad, fiyat ve para birimi belirleyip linki müşteriye iletin.", "Name the agreed milestone, set the price and currency, and share the link with your client."},
				{"Teslimden önce panelde tutarı ve ödeme durumunu kontrol edin. Ödeme kimliğini proje kaydına ekleyin.", "Check the amount and payment status in the dashboard before delivery. Save the payment ID with your project records."},
			},
			Related: []string{"/products/payment-links", "/products/invoices", "/pricing"},
		},
		{
			Path: "/solutions/charity", Illustration: "wallet",
			Title: bilingual{"Kampanyaya özel bağış linkleri", "Donation links for each campaign"},
			Summary: bilingual{
				"Bağışçı tutarı kendi cüzdanında seçer. Her kampanya için ayrı bir bağlantı kullanarak gelen ödemeleri ayırabilir, kampanya sonunda yeni ödeme sayfalarının açılmasını durdurabilirsiniz.",
				"Donors choose the amount in their wallets. A separate link for each campaign helps track contributions and lets you stop new checkouts when the campaign ends.",
			},
			Action: bilingual{"Bağışları kampanyaya göre izleyin", "Track donations by campaign"},
			Steps: []bilingual{
				{"Kuruluşunuzun bağış kabulüne uygunluğunu kontrol edin. Kampanyanın adıyla bir bağış linki oluşturun.", "Check your organization’s eligibility to receive donations. Create a donation link named for the campaign."},
				{"Bağlantıyı kampanya sayfasında paylaşın. Onaylanan bağışları varlık ve ağ bazında kaydedin.", "Share the link on the campaign page. Record confirmed contributions by asset and network."},
				{"Kampanya sona erdiğinde linki devre dışı bırakın. Daha önce açılmış ödeme sayfalarına gelen bağışları ayrıca takip edin.", "Deactivate the link when the campaign closes. Keep tracking contributions from checkouts that were already open."},
			},
			Related: []string{"/products/donations", "/products/payment-button", "/help/guides"},
		},
		{
			Path: "/solutions/payroll", Illustration: "vault",
			Title: bilingual{"Maaş ödemelerinde işlem takibi", "Tracking payroll transfers"},
			Summary: bilingual{
				"Gateway, uygun hesaplarda transfer taleplerinin durumunu gösterir. Ücret, vergi ve kesinti hesapları bordro sisteminizde kalır. Her transfer ayrı onay gerektirir.",
				"Gateway shows the status of transfer requests for eligible accounts. Your payroll system calculates wages, taxes and deductions. Each transfer requires separate approval.",
			},
			Action: bilingual{"Bordro kayıtlarını transferlerle karşılaştırın", "Match payroll records to transfers"},
			Steps: []bilingual{
				{"Ödeme yönteminin ilgili bölgede ve çalışan sözleşmesinde uygunluğunu bordro ekibinizle değerlendirin.", "Have your payroll team review whether the payment method is permitted in the region and under the employment agreement."},
				{"Uygun ödemelerde alıcı adresini, ağı ve net tutarı yetkili bir kişiyle kontrol edin. Kişisel bordro bilgilerini işlem notuna yazmayın.", "For eligible payments, have an authorized reviewer check the address, network and net amount. Keep personal payroll data out of transfer notes."},
				{"Talep kimliğini ilgili bordro satırına bağlayın. Bekleyen veya reddedilen talepleri tamamlanan transferlerden ayrı izleyin.", "Link the request ID to the relevant payroll entry. Track pending and rejected requests separately from completed transfers."},
			},
			Related: []string{"/funds/mass-payouts", "/help/contact", "/pricing"},
		},
		{
			Path: "/solutions/travel", Illustration: "scan",
			Title: bilingual{"Seyahat ve konaklama ödemeleri", "Travel and hospitality payments"},
			Summary: bilingual{
				"Rezervasyon kaporasını ve kalan tutarı ayrı ayrı takip edin. Ödeme sayfasının süresiyle odanın ne kadar süre ayrılacağını kendi rezervasyon sisteminizde eşleştirin.",
				"Track deposits and outstanding balances separately. Use your booking system to align checkout expiry with the time you hold a room.",
			},
			Action: bilingual{"Kapora ile rezervasyonu eşleştirin", "Match a deposit to a reservation"},
			Steps: []bilingual{
				{"Kapora ve kalan tutar için aynı rezervasyona bağlı iki farklı sipariş numarası kullanın.", "Use two different order numbers linked to the same booking, one for the deposit and one for the balance."},
				{"Kapora onaylandığında tutarı ve oda müsaitliğini kontrol ederek rezervasyonu kesinleştirin.", "When the deposit is confirmed, check the amount and room availability before confirming the booking."},
				{"Süresi geçen veya iptal edilen rezervasyona ödeme gelirse incelemeye alın. Uygun iadeler için ayrıca onay talep edin.", "Review payments received after expiry or cancellation. Request separate approval for eligible refunds."},
			},
			Related: []string{"/products/invoices", "/products/payment-links", "/funds/customer-operations"},
		},
		{
			Path: "/solutions/affiliate-networks", Illustration: "confirmations",
			Title: bilingual{"Satış ortağı komisyonları", "Affiliate commission payments"},
			Summary: bilingual{
				"Satış ağı komisyonları hesaplar, Gateway ise her transferin durumunu gösterir. Bir ödeme talebini ilgili ortak ve hakediş dönemiyle eşleştirerek mükerrer ödemeleri önleyin.",
				"Your network calculates commissions and Gateway tracks each transfer. Match each request to an affiliate and earning period to help prevent duplicate payouts.",
			},
			Action: bilingual{"Hakedişleri dönem sonunda kontrol edin", "Reconcile commissions at period end"},
			Steps: []bilingual{
				{"İade ve iptalleri hesaba katarak her ortağın net hakedişini kendi sisteminizde belirleyin.", "Calculate each affiliate’s net commission in your system after refunds and cancellations."},
				{"Her hakediş için benzersiz bir Idempotency-Key belirleyin. Aynı talebi yeniden gönderirken anahtarı ve içeriği değiştirmeyin.", "Assign each commission a unique Idempotency-Key. Reuse the same key and request body when retrying that request."},
				{"Talep kimliğini saklayın ve transfer kesinleştiğinde ilgili hakedişi ödendi olarak işaretleyin.", "Save the payout ID and mark the commission as paid when the transfer is finalized."},
			},
			Related: []string{"/funds/partner-payouts", "/products/api", "/help/guides"},
		},
		{
			Path: "/solutions/ai", Illustration: "webhook",
			Title: bilingual{"Yapay zekâ hizmetleri için kullanım paketleri", "Usage packs for AI services"},
			Summary: bilingual{
				"Sabit fiyatlı bir kullanım paketi satın alındığında müşterinin kotasını güncelleyin. Model çağrılarını ve tüketilen kredileri kendi uygulamanız ölçer.",
				"Update a customer’s quota when they buy a fixed-price usage pack. Your application meters model calls and tracks how many credits customers use.",
			},
			Action: bilingual{"Ödemeyi doğru çalışma alanına bağlayın", "Apply a purchase to the right workspace"},
			Steps: []bilingual{
				{"Paketin kredi miktarını, fiyatını ve çalışma alanı kimliğini sipariş kaydına ekleyin.", "Save the credit quantity, price and workspace ID with the order."},
				{"Sipariş için bir ödeme açın. API anahtarlarını, kullanıcı istemlerini ve model çıktısını ödeme açıklamasına eklemeyin.", "Create a checkout for the order. Keep API keys, user prompts and model output out of the payment description."},
				{"İmzalı bildirimi ve ödenen tutarı doğrulayın. Siparişin işlendiğini kaydedip kredileri aynı işlem içinde hesaba ekleyin.", "Verify the signed notification and the paid amount. Mark the order as processed and add credits in the same transaction."},
			},
			Related: []string{"/products/api", "/products/payment-links", "/products/subscriptions"},
		},
	}
}
