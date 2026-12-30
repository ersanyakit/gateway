(() => {
  "use strict";
  const tool = document.getElementById("catalog-tool");
  if (!tool) return;

  const form = tool.querySelector("form");
  const kind = tool.dataset.tool;
  const field = id => tool.querySelector("#tool-" + id);
  const tr = tool.lang === "tr";
  const text = (turkish, english) => tr ? turkish : english;
  const message = field("message");
  const report = (value, error = false) => {
    message.classList.toggle("tool-error", error);
    message.textContent = value;
  };
  form.addEventListener("input", () => report(""));

  // Never navigate to supplied text. Keep only the token from an exact,
  // same-origin path and reconstruct each destination locally.
  function readToken(checkout) {
    let path = field("url").value.trim();
    if (checkout && /^[a-f0-9]{48}$/i.test(path)) return path.toLowerCase();
    if (path.startsWith(location.origin + "/")) path = path.slice(location.origin.length);
    const pattern = checkout
      ? /^\/checkout\/([a-f0-9]{48})(?:\?lang=[a-zA-Z]{2,3}(?:-[a-zA-Z0-9]{2,8})*)?$/
      : /^\/payment-links\/([a-f0-9]{36})(?:\?lang=[a-zA-Z]{2,3}(?:-[a-zA-Z0-9]{2,8})*)?$/;
    const match = path.match(pattern);
    return match ? match[1] : "";
  }

  // readToken already requires an exact local path and an optional BCP 47 tag.
  function languageQuery() {
    const query = field("url").value.trim().split("?")[1];
    return query ? "?" + query : "";
  }

  function linkError() {
    report(kind === "checkout"
      ? text("Bu siteye ait /checkout/ bağlantısını veya 48 haneli takip kodunu girin.", "Enter a /checkout/ link from this site or a 48-digit hexadecimal tracking code.")
      : text("Bu siteye ait, /payment-links/ içeren ürün linkini girin.", "Enter a product link from this site containing /payment-links/."), true);
    field("url").focus();
  }

  if (kind === "checkout") {
    form.addEventListener("submit", event => {
      event.preventDefault();
      const token = readToken(true);
      if (!token) return linkError();
      location.assign("/checkout/" + token + languageQuery());
    });
    return;
  }

  if (kind === "button" || kind === "widget") {
    const label = field("label");
    const html = field("html");
    const card = kind === "widget";
    const update = () => {
      const caption = label.value.trim();
      field("caption").textContent = caption;
      const token = readToken(false);
      field("source").hidden = !token || !caption;
      html.value = "";
      if (!token || !caption) return;
      const link = document.createElement("a");
      link.href = location.origin + "/payment-links/" + token + languageQuery();
      link.referrerPolicy = "no-referrer";
      if (card) {
        const brand = document.createElement("strong");
        brand.textContent = "Gateway";
        link.append(brand);
      }
      const title = document.createElement("span");
      title.textContent = caption;
      link.append(title);
      // Serialize text nodes, never interpret custom labels as HTML. Styles
      // belong to the exported snippet only and require no hosted scripts.
      const style = card
        ? "display:inline-flex;flex-direction:column;gap:8px;padding:20px 28px;border:1px solid #e1ebf5;border-radius:16px;background:#f3f9ff;color:#0068c3"
        : "display:inline-block;padding:14px 22px;border-radius:24px;background:#0088ff;color:white";
      html.value = link.outerHTML.replace("<a ", '<a style="' + style + ';font:600 16px/1.4 sans-serif;text-decoration:none" ');
    };
    form.addEventListener("input", update);
    update();
    form.addEventListener("submit", async event => {
      event.preventDefault();
      update();
      if (!readToken(false)) return linkError();
      if (!html.value) {
        label.focus();
        return report(text("Düğme yazısını girin.", "Enter the button text."), true);
      }
      const snippet = html.value;
      try {
        await navigator.clipboard.writeText(snippet);
        if (html.value === snippet) report(text("HTML kodu kopyalandı.", "HTML copied."));
      } catch {
        if (html.value !== snippet) return;
        html.focus();
        html.select();
        report(text("Seçili HTML kodunu kopyalayın.", "Copy the selected HTML."));
      }
    });
    return;
  }

  if (kind === "qr") {
    const preview = field("qr");
    const image = field("code");
    const download = preview.querySelector("a");
    const reset = () => {
      preview.hidden = true;
      image.removeAttribute("src");
      download.removeAttribute("href");
    };
    form.addEventListener("input", reset);
    image.addEventListener("load", () => {
      if (!image.hasAttribute("src") || !image.naturalWidth) return;
      download.href = image.src;
      preview.hidden = false;
      report(text("QR kod hazır.", "QR code ready."));
    });
    image.addEventListener("error", () => {
      if (!image.hasAttribute("src")) return;
      reset();
      report(text("QR kod yüklenemedi. Linki kontrol edip yeniden deneyin.", "Could not load the QR code. Check your link and try again."), true);
    });
    form.addEventListener("submit", event => {
      event.preventDefault();
      reset();
      const token = readToken(false);
      if (!token) return linkError();
      report(text("QR kod hazırlanıyor…", "Creating QR code…"));
      image.src = "/tools/link-qr/" + token + ".png";
    });
    return;
  }

  if (kind === "net") {
    const result = field("result");
    const decimal = input => {
      const value = input.value.trim();
      if (!/^\d{1,40}(?:[.,]\d{1,18})?$/.test(value)) return null;
      const [whole, fraction = ""] = value.split(/[.,]/);
      return { units: BigInt(whole + fraction), scale: fraction.length };
    };
    const format = (units, scale) => {
      const digits = units.toString().padStart(scale + 1, "0");
      const fraction = digits.slice(-scale).replace(/0+$/, "");
      return digits.slice(0, -scale) + (fraction ? (tr ? "," : ".") + fraction : "");
    };
    form.addEventListener("input", () => { result.hidden = true; });
    form.addEventListener("submit", event => {
      event.preventDefault();
      const gross = decimal(field("amount"));
      const rate = decimal(field("rate"));
      result.hidden = true;
      if (!gross || gross.units <= 0n) {
        field("amount").focus();
        return report(text("Binlik ayırıcı kullanmadan sıfırdan büyük bir tutar girin.", "Enter a positive amount without thousands separators."), true);
      }
      if (!rate || rate.units > 100n * 10n ** BigInt(rate.scale)) {
        field("rate").focus();
        return report(text("0 ile 100 arasında bir yüzde girin.", "Enter a percentage between 0 and 100."), true);
      }
      // Use a common integer scale throughout, including the percentage.
      const scale = gross.scale + rate.scale + 2;
      const fee = gross.units * rate.units;
      const net = gross.units * 10n ** BigInt(rate.scale + 2) - fee;
      field("fee").textContent = format(fee, scale);
      field("net").textContent = format(net, scale);
      result.hidden = false;
      report(text("Net tutar ", "Net amount ") + field("net").textContent);
    });
    return;
  }

  if (kind === "reminder") {
    const date = field("date");
    const now = new Date();
    const pad = n => String(n).padStart(2, "0");
    date.min = [now.getFullYear(), pad(now.getMonth() + 1), pad(now.getDate())].join("-");
    // RFC 5545 folds content lines at 75 octets, never inside a UTF-8 character.
    const encoder = new TextEncoder();
    function fold(line) {
      let length = 0;
      let out = "";
      for (const char of line) {
        const bytes = encoder.encode(char).length;
        if (length + bytes > 75) {
          out += "\r\n ";
          length = 1;
        }
        out += char;
        length += bytes;
      }
      return out;
    }
    form.addEventListener("submit", event => {
      event.preventDefault();
      const plan = field("plan").value.trim();
      if (!plan) {
        field("plan").focus();
        return report(text("Abonelik adını girin.", "Enter a subscription name."), true);
      }
      const title = text("Yenileme – ", "Renewal – ") + plan.replace(/[\x00-\x1f\x7f]/g, " ").replace(/[\\,;]/g, "\\$&");
      const stamp = new Date().toISOString().replace(/[-:]/g, "").replace(/\.\d+Z$/, "Z");
      const uid = crypto.getRandomValues(new Uint32Array(4)).join("-");
      const lines = [
        "BEGIN:VCALENDAR", "VERSION:2.0", "PRODID:-//Gateway//Renewals//EN",
        "BEGIN:VEVENT", "UID:" + uid + "@gateway", "DTSTAMP:" + stamp,
        "DTSTART:" + date.value.replace(/-/g, "") + "T090000", "DURATION:PT15M",
        "SUMMARY:" + title, "BEGIN:VALARM", "TRIGGER:PT0S", "ACTION:DISPLAY",
        "DESCRIPTION:" + title, "END:VALARM", "END:VEVENT", "END:VCALENDAR", ""
      ];
      const file = new Blob([lines.map(fold).join("\r\n")], { type: "text/calendar;charset=utf-8" });
      const url = URL.createObjectURL(file);
      const link = document.createElement("a");
      link.href = url;
      link.download = "gateway-renewal.ics";
      link.click();
      setTimeout(() => URL.revokeObjectURL(url), 10000);
      report(text("Dosyayı açıp takviminize ekleyin.", "Open the file to add it to your calendar."));
    });
  }
})();
