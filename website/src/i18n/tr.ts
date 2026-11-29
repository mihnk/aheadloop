import type { Copy } from './en';

/* Turkish copy. Typed against the English object: every key must exist. */
export const tr: Copy = {
  meta: {
    title: 'Aheadloop — Kodlama ajanları için sürekli doğrulama',
    description:
      'Kodlama ajanları için sürekli doğrulama. Ajanlar çalışırken kodu doğrulayın, yürütmeyi paylaşılan altyapıda koordine edin ve güvenilir doğrulama kanıtını CI’a taşıyın. Kendi altyapınızda: makinenizde ya da yönettiğiniz sunucularda.',
  },
  nav: {
    label: 'Ana menü',
    home: 'Aheadloop ana sayfa',
    product: 'Ürün',
    agents: 'Ajanlar',
    evidence: 'Kanıtlar',
    start: 'Başlarken',
    roadmap: 'Yol haritası',
    lang: 'Dil',
    status: 'Erken alfa',
  },
  tags: {
    illustrative: 'Temsilî',
    observed: 'Gerçek ajanlarla gözlem',
    tested: 'Test edildi',
    fig: 'Şekil',
  },
  footer: {
    tagline: 'Kodlama ajanları için sürekli doğrulama.',
    product: 'Ürün',
    project: 'Proje',
    note: 'Bir mihnk projesi. Erken alfa 0.1.0-alpha.1; kaynak kod GitHub’da, Apache License 2.0 ile.',
  },

  home: {
    eyebrow: 'Ajanlar için doğrulama altyapısı',
    title: 'Kodlama ajanları için <span>sürekli doğrulama.</span>',
    lead: 'Ajanlar çalışırken kodu doğrulayın, yürütmeyi paylaşılan altyapıda koordine edin ve güvenilir doğrulama kanıtını CI’a taşıyın. Aheadloop, ajan çalışırken değişikliklerinin anlık görüntüleri üzerinde derlemeyi, testleri ve linter’ları kendi makinenizde ya da yönettiğiniz worker’larda çalıştırır; ajan hâlâ çalışırken neyin bozulduğunu söyler ve ajan “bitti” demeden önce teslim edilecek kodun tam kendisini bir kez daha kontrol eder.',
    ctaStart: 'Başlarken',
    ctaEvidence: 'Kanıtları gör',
    meta: 'Kendi altyapınızda · Claude Code ve Codex hook’ları, diğer ajanlar komut satırıyla · erken alfa',

    loopsTitle: 'İki döngü',
    loopsCaption:
      'Dış döngü klasik olanı: ajan işi bitirir, push eder ve CI’ın bir commit hakkında rapor vermesini bekler. Aheadloop ajanın kendisinin etrafına bir iç döngü ekler; sorunlar daha hiçbir şey push edilmeden yakalanıp düzeltilebilir. CI’ınız yerinde kalır.',
    classic: {
      title: 'Klasik döngü',
      sub: 'iş bittikten sonra doğrulama',
      nodes: ['kod yaz', 'commit', 'push', 'kuyruk', 'CI çalışır', 'logları oku'],
      idle: 'ajan bekler',
    },
    inner: {
      title: 'Aheadloop ile',
      sub: 'iş sürerken doğrulama',
      center: 'ajan',
      nodes: ['değişiklik', 'kontrol', 'geri bildirim'],
      gate: 'bitti = doğrulandı',
      out: 'sonra her zamanki gibi commit, PR ve CI',
    },

    diffEyebrow: 'Ne değişir',
    diffTitle: 'Aynı ajan, aynı kontroller. Farklı an.',
    diffCols: ['', 'Klasik CI', 'Aheadloop'],
    diffRows: [
      ['Kontroller ne zaman çalışır', 'Bir commit push edildikten sonra', 'Ajan çalışırken'],
      ['Ne kontrol edilir', 'Bir commit', 'Çalışma kopyası, commit edilmemiş dosyalar dahil'],
      ['Hatayı kim duyar', 'Pipeline’ı açan kişi', 'Ajan, hâlâ çalışırken'],
      ['“Geçti” ne demek', 'O commit bir ara geçmiş', 'Bu içerik, tam şu an geçti'],
      [
        'Birden çok ajanla',
        'İşler sıraya girer; CI hangi ajanın beklediğini bilmez',
        'Bekleyen ajan önce, eskimiş iş durur, aynı işler paylaşılır',
      ],
      [
        'Nerede çalışır',
        'Barındırılan ya da kendi runner’larınız',
        'Makineniz, kod orada kalır; ya da yönettiğiniz bir sunucu ve worker’lar',
      ],
    ],
    diffNote:
      'Aheadloop CI’ın yerini almaz. Sorunları push’tan önce yakalar ve aheadloop ci verify, pipeline’ınızın içinde commit’in tam kendisini kontrol edebilir; neyin merge edileceğine yine dal koruması ve zorunlu durum kontrolleri karar verir.',

    pillarsEyebrow: 'İlkeler',
    pillars: [
      {
        title: 'Kontroller işi takip eder',
        text: 'Ajanın düzenlemeleri durulduğunda çalışma kopyasının, commit edilmemiş dosyalar dahil anlık görüntüsü alınır ve arka planda doğrulanır; eskimiş istekler yenileriyle değiştirilir. Commit yok, push yok, başlamak için beklemek yok.',
      },
      {
        title: 'Ajanlar çarpışmaz',
        text: 'Makinenizde ya da sunucuda, tüm ajanlar için tek kuyruk. Bekleyen ajan önce gelir, eskimiş iş bırakılır, aynı anda çalışan aynı kontroller bir kez çalışır.',
      },
      {
        title: 'Bitti, doğrulandı demek',
        text: 'Ajan bitirmeden önce içeriğin tam kendisi kontrol edilir. Eskimiş, eksik ya da kesilmiş bir sonuç asla geçti sayılmaz.',
      },
    ],

    evidenceEyebrow: 'Kanıtlar',
    evidenceTitle: 'Test edildi, testlerin adıyla.',
    evidence: [
      {
        value: 'Kâhin',
        label:
          'yerel Docker uçtan uca testlerinde geçen kapılar, bağımsız ve sıfırdan bir çalıştırmayla yeniden doğrulanır',
        tag: 'tested',
        source: 'test/e2e/e2e_test.go · test/e2e/reuse_test.go',
      },
      {
        value: 'kill -9',
        label:
          'doğrulama sırasında öldürülen servis yeniden başladığında iş kesildi olarak işaretlenir, asla geçti olarak değil',
        tag: 'tested',
        source: 'test/e2e/e2e_test.go',
      },
      {
        value: 'exit 10',
        label:
          'aheadloop ci verify, iddia ettiği commit’in tam kendisi olmayan bir checkout’u reddeder',
        tag: 'tested',
        source: 'internal/gitsource · internal/engine/ci_test.go',
      },
    ],
    evidenceLink: 'Neyin test edildiği, neyin edilmediği',

    agentsEyebrow: 'Ajanlar',
    agentsTitle: 'Zaten kullandığınız ajanla çalışır.',
    agents: [
      {
        name: 'Claude Code',
        how: 'proje hook’ları',
        cmd: 'aheadloop integration install claude-code',
      },
      { name: 'Codex', how: 'proje hook’ları', cmd: 'aheadloop integration install codex' },
      {
        name: 'Diğer tüm ajanlar',
        how: 'komut satırı',
        cmd: 'aheadloop integration install generic',
      },
    ],
    agentsLink: 'Entegrasyon nasıl çalışır',

    closingTitle: 'Ajanlarınız çalışırken doğrulayın.',
    closingText: 'Docker olan bir makinede beş komut.',
  },

  product: {
    description:
      'Aheadloop nasıl çalışır: çalışma alanı görüntüleri, sıkılaştırılmış konteyner kontrolleri, ajanı gözeten zamanlama ve tam koda bağlı kapılar; makinenizde ya da yönettiğiniz sunucularda.',
    eyebrow: 'Ürün',
    title: 'Aheadloop nasıl çalışır.',
    lead: 'Tek bir ikili dosya ve projenizdeki <code>aheadloop.json</code>. Bağımsız modda makinenizde yerel bir servistir; dağıtık modda, Docker sunucularında ya da Kubernetes’te yönettiğiniz worker’larla çalışan merkezî bir sunucudur. Her iki durumda da kendi altyapınızda çalışır.',

    sessionTitle: 'Bir oturum',
    sessionCaption:
      'Örnek bir oturum. Kontroller çalışırken ajan çalışmaya devam eder; “bitti” demeden önce son kod için bekler.',
    story: {
      agent: 'Ajan',
      writing: 'kod yazıyor',
      fixing: 'testi düzeltiyor, devam ediyor',
      waits: 'bekler',
      done: 'bitti ✓',
      check1: 'kontrol: test kırıldı',
      check2: 'kontrol: geçti',
      check3: 'son kodu kontrol ediyor',
      start: 'başlangıç',
      time: 'zaman',
      steps: [
        {
          title: 'Kontroller kendiliğinden başlar',
          text: 'Ajanın düzenlemeleri, durulduklarında arka planda doğrulanır.',
        },
        {
          title: 'Hatalar anında geri gelir',
          text: 'Bir test kırılır. Ajan bunu hemen öğrenir ve durmadan düzeltir.',
        },
        {
          title: '“Bitti” kontrol edilir',
          text: 'Ajan bitirdiğini söylediğinde teslim edilecek kodun tam kendisi kontrol edilir.',
        },
        {
          title: 'Kırık iş geri gönderilir',
          text: 'Geçerse ajan bitirir. Kırılırsa hatayı alır ve işe geri döner.',
        },
      ],
    },

    archTitle: 'Ne nerede çalışır',
    archCaption:
      'Bağımsız mod: her şey kendi makinenizde. Ajanlar servise hook’lar ya da CLI üzerinden, bir Unix soketiyle bağlanır; kontroller Docker konteyneri olarak çalışır; web konsolu yalnızca okur. Dağıtık modda aynı motor merkezî bir sunucuda çalışır, kontrolleri worker’lar çalıştırır ve istemciler karşılıklı TLS ile bağlanır.',
    arch: {
      machine: 'Makineniz',
      agents: 'Kodlama ajanları',
      agentsSub: 'Claude Code · Codex · diğer CLI ajanları',
      hooks: 'hook’lar / CLI',
      daemon: 'aheadloop servisi',
      daemonSub: 'görüntüler · kuyruk · kanıt · kapılar',
      socket: 'Unix soketi, yalnızca sahibi',
      docker: 'Docker',
      dockerSub: 'her kontrol için bir konteyner',
      console: 'aheadloop ui',
      consoleSub: 'salt okunur web konsolu',
      repo: 'Deponuz',
      repoSub: 'aheadloop.json · çalışma kopyası',
    },

    partsEyebrow: 'Parçalar',
    parts: [
      {
        n: '01',
        title: 'Anlık görüntü',
        text: 'Her doğrulama, çalışma kopyasının değiştirilemez bir görüntüsüyle başlar: commit edilmemiş dosyalar dahil, <code>.gitignore</code> kurallarına uyulur, yaygın gizli dosyalar dışarıda kalır. Görüntüler içerik adreslidir; değişmeyen dosyalar bir kez saklanır.',
        facts: ['commit gerekmez', 'içerik adresli', 'otomatik temizlenir'],
      },
      {
        n: '02',
        title: 'Çalıştırma',
        text: 'Her kontrol kendi konteynerinde çalışır: varsayılan olarak root olmayan kullanıcı, salt okunur kök dosya sistemi, tüm yetkiler (capabilities) kaldırılmış, ağ yok, makinedeki kimlik bilgileri yok; CPU, bellek ve süre sınırları var. Çıktı sınırlıdır; konteynerler bir çökmeden sonra da temizlenir. Kubernetes’te kontroller kısıtlanmış Job’lar olarak çalışır.',
        facts: [
          'varsayılan 2 CPU · 2 GiB · 600 sn',
          'varsayılan olarak ağ kapalı',
          'sınırlı çıktı',
        ],
      },
      {
        n: '03',
        title: 'Koordinasyon',
        text: 'Makinenizde ya da sunucuda, tüm oturumlar tek kuyruğu paylaşır. Kuyruk geliştiriciler arasında (sunucuda ayrıca ağırlıklı ekipler arasında) adildir, bir ajanın beklediği kontrolleri öne alır ve 60 saniyeden uzun bekleyen işe sıra verir. Yeni bir istek, aynı oturumun kimsenin beklemediği eski isteklerini geçersiz kılar; aynı anda çalışan aynı kontroller tek çalıştırmayı paylaşır.',
        facts: ['ajanı gözetir', 'aç kalmaya karşı koruma', 'sınırlı kuyruk'],
      },
      {
        n: '04',
        title: 'Kapı',
        text: 'Kapı, çalışma alanının şu anki hâli hakkında tek bir soruyu yanıtlar. Geçti sonucu tam görüntüye, onaylı politikaya ve imaj digest’i dahil çalıştırma ortamına bağlıdır. Güvenli tarafta kalır.',
        facts: [
          'passed · failed · pending · unknown',
          'açıkça onaylanmış politika',
          'tek başına bir merge denetimi değil',
        ],
      },
    ],

    statesTitle: 'Dört yanıt, tahmin yok',
    states: [
      ['passed', 'Tüm zorunlu kontroller tam bu içerik, politika ve ortam için geçti.'],
      ['failed', 'Bu içerik için zorunlu bir kontrol başarısız oldu.'],
      ['pending', 'Zorunlu kontroller hâlâ çalışıyor.'],
      ['unknown', 'Kullanılabilir sonuç yok: eskimiş, eksik ya da kesilmiş. Asla geçti sayılmaz.'],
    ],

    feedbackTitle: 'Ajanın üzerinde çalışabileceği geri bildirim',
    feedbackText:
      'Hatalar <code>aheadloop.feedback/v1</code> olarak döner: hangi zorunlu kontrollerin başarısız olduğu, görüntüdeki dosyalara çözülen <code>dosya:satır</code> konumları, yaygın kimlik bilgisi biçimleri gizlenmiş kısa alıntılar ve sonraki adım. Kontrol çıktısı talimat olarak değil, güvenilmeyen veri olarak etiketlenir.',
    feedbackCaption: 'Kısaltılmış örnek',
  },

  agents: {
    description:
      'Aheadloop, Claude Code ve Codex içinde projeye özel hook’larla, diğer tüm ajanlarla komut satırı üzerinden çalışır.',
    eyebrow: 'Ajanlar',
    title: 'Ajanların zaten sahip olduğu hook’larla, döngünün içinde.',
    lead: 'Claude Code ve Codex, bir oturumun belirli anlarında komut çalıştırır. Aheadloop bu anlara projeye özel küçük bir hook seti kurar. Diğer ajanlar komut satırını kullanır.',

    cards: [
      {
        name: 'Claude Code',
        text: 'Hook’lar <code>.claude/settings.local.json</code> içinde (ekiple paylaşmak için <code>--scope project</code> ile <code>.claude/settings.json</code>). Bir hata ajanı arka planda uyandırır.',
        cmd: 'aheadloop integration install claude-code',
        tested: '2.1.329 ile etkileşimsiz denendi (claude -p)',
      },
      {
        name: 'Codex',
        text: 'Hook’lar <code>.codex/hooks.json</code> içinde. Projeye güvenir ve her hook’u Codex’te incelersiniz; Aheadloop Codex güven ayarlarını asla değiştirmez.',
        cmd: 'aheadloop integration install codex',
        tested: 'Codex CLI 0.167.0-alpha.3.2 ile denendi (codex exec)',
      },
      {
        name: 'Diğer tüm ajanlar',
        text: '<code>verify --async</code>, <code>wait</code>, <code>feedback</code> ve <code>gate</code> kullanın. <code>AGENTS.md</code> dosyasına yönetilen bir talimat bloğu yazılır.',
        cmd: 'aheadloop integration install generic',
        tested: 'Belirli bir ajanla denenmedi',
      },
    ],

    lifecycleTitle: 'Her anda ne olur',
    lifecycleCaption: 'Claude Code ve Codex hook olayları ve Aheadloop’un her biriyle yaptığı.',
    lifecycle: [
      [
        'SessionStart',
        'Ajan oturumunu projeye bağlar ve ajana doğrulamanın nasıl işlediğini anlatır.',
      ],
      [
        'PostToolUse',
        'Düzenlemeler ve kabuk komutlarından sonra bir değişiklik sinyali. Sinyaller birleştirilir; çalışma alanı durulunca tek doğrulama çalışır.',
      ],
      [
        'arka plan',
        'Zorunlu bir kontrol başarısız olursa ajan, çalışmaya devam ederken bunu öğrenir. Başarılı sonuç en fazla bir kez, bağlam olarak bildirilir.',
      ],
      [
        'Stop',
        'Ajan bitirmek istediğinde kapı mevcut çalışma alanı için kontrol edilir. Başarısızsa ajan kısa bir geri bildirimle geri gönderilir.',
      ],
      ['SessionEnd', 'Oturumu bitirir. Çalışmakta olan istekler tamamlanır.'],
    ],

    guardTitle: 'Ajanı asla kapana kıstırmaz',
    guard: [
      'Varsayılan olarak art arda en fazla üç engel.',
      'Değişmemiş bir çalışma alanında asla ikinci kez engellemez.',
      'Sonuç bekleniyor ya da bilinmiyorsa ajan, bir mesajla bitirebilir.',
      'Bir hook içinde bir şey ters giderse ajan, Aheadloop yokmuş gibi devam eder.',
    ],

    installTitle: 'Dikkatli bir meslektaş gibi kurulur',
    install: [
      [
        'Projeye özel',
        'Global hiçbir şey yazılmaz: <code>~/.claude</code> yok, <code>~/.codex</code> yok.',
      ],
      [
        'Koruyucu',
        'Diğer hook’lar, anahtarlar ve sıraları olduğu gibi kalır. Geçersiz JSON asla üzerine yazılmaz.',
      ],
      [
        'İncelenebilir',
        '<code>--dry-run</code> farkı gösterir; her yazımdan önce zaman damgalı bir yedek alınır.',
      ],
      ['Geri alınabilir', '<code>uninstall</code> yalnızca Aheadloop’un girdilerini kaldırır.'],
    ],
  },

  evidence: {
    description:
      'Aheadloop’un arkasındaki testler ve belgelenmiş ajan çalışmaları, her birinin neyi kapsadığı ve henüz neyin ölçülmediği.',
    eyebrow: 'Kanıtlar',
    title: 'İddia değil, test.',
    lead: 'Bu sayfadaki her ifade, onu destekleyen testi ya da belgeyi Aheadloop deposundaki yeriyle birlikte verir. Henüz ölçülmemiş ya da test edilmemiş bir şey varsa bunu söylüyoruz.',

    correctTitle: 'Doğruluk',
    correctTag: 'test/e2e · gerçek Docker',
    correctText:
      'Kırık kodu geçiren bir kapı, hiç kapı olmamasından kötüdür. Yerel Docker uçtan uca testlerinde, bir testin geçmesini beklediği her kapı bağımsız bir kâhin tarafından yeniden doğrulanır: çalışma alanının, Aheadloop’un görüntü kodu kullanılmadan alınmış düz bir kopyası; her zorunlu kontrol ağsız ve önbelleksiz, yeni bir konteynerde çalıştırılır. Bir uyuşmazlık, testi yanlış kapı kabulü olarak düşürür.',
    correct: [
      [
        'Kâhin',
        'test/e2e/e2e_test.go ve integrations_test.go içinde; sonuç yeniden kullanımı testleri (test/e2e/reuse_test.go) ve bazı demo betikleri kapıyı, yeni bir servis dizininde, saklanmış sonuç olmadan ve boş önbelleklerle yapılan sıfırdan bir doğrulamayla karşılaştırır',
      ],
      [
        'kill -9',
        'doğrulama sırasında öldürülen servis yeniden başladığında iş kesildi olarak işaretlenir, asla geçti olarak değil; kapı unknown olur (TestDaemonCrashDuringVerification)',
      ],
    ],
    correctNote:
      'Her uçtan uca test kâhini çalıştırmaz: dağıtık testler kapı sonuçlarını doğrudan kontrol eder.',

    realTitle: 'Gerçek ajan oturumları',
    realTag: 'Claude Code ve Codex · etkileşimsiz',
    realText:
      'Hook entegrasyonları gerçek ajanlarla, etkileşimsiz modda denendi. Gözlenenler docs/agent-integrations.md (Tested coverage) bölümünde kayıtlıdır; bu çalışmalardan süre ölçümü yayımlanmadı.',
    real: [
      [
        'Gözlendi',
        'Claude Code 2.1.329 (claude -p) ve Codex CLI 0.167.0-alpha.3.2 (codex exec) ile: oturum eşleştirme, değişiklik algılama, erken hata bildirimi, bitirmenin engellenmesi ve oturum sonu',
      ],
      ['Sürdürme', 'Claude Code oturumunun, ajan süreci öldürüldükten sonra sürdürülmesi'],
      [
        'Henüz yok',
        'gerçek bir ajanla: etkileşimli (TUI) oturumlar, Codex’te sürdürme ve alt ajan takibi (yalnızca birim testleri)',
      ],
    ],
    realLimits:
      'test/e2e/integrations_test.go içindeki fixture tabanlı hook testleri kaydedilmiş girdileri yeniden oynatır; sağlayıcı doğrulaması değildir.',

    nextTitle: 'Henüz ölçülmedi ya da test edilmedi',
    next: [
      'Bir CI düzenine göre hız ya da verim: yayımlanmış bir karşılaştırma sonucu yok.',
      'Ekiplerin günlük işlerinde kullanımı.',
      'Ajanın açık beklemeler dışında kaybettiği zaman, örneğin yoklama ya da boşta kalma.',
      'Yerel bir kind kümesi dışında Kubernetes; ayrı fiziksel makineler arasında dağıtık çalışma.',
    ],
  },

  start: {
    description: 'Aheadloop için gereksinimler, beş komut, aheadloop.json ve CLI referansı.',
    eyebrow: 'Başlarken',
    title: 'Depodan doğrulanmış koda.',
    lead: 'Aheadloop 0.1.0-alpha.1 bir erken alfa sürümü. macOS ya da Linux arşivini <a href="https://github.com/mihnk/aheadloop/releases/tag/v0.1.0-alpha.1">sürüm sayfasından</a> indirin, <code>SHA256SUMS</code> ile doğrulayın ve içindeki <code>INSTALL.md</code>’yi izleyin; ya da <a href="https://github.com/mihnk/aheadloop">kaynaktan</a> derleyin. Burada bağımsız mod anlatılıyor; merkezî sunucu, Kubernetes ve CI kurulumları deponun belgelerinde.',
    reqTitle: 'Gereksinimler',
    req: [
      'macOS ya da Linux',
      'Çalışan Docker Engine ya da Docker Desktop',
      'Go 1.27 ya da üstü, yalnızca kaynaktan derlemek için',
      'git (önerilir; görüntüler o zaman .gitignore’a uyar)',
      'Node.js 22 ve pnpm, yalnızca gömülü web konsolunu kaynaktan derlemek için',
    ],
    stepsTitle: 'Beş komut',
    steps: [
      ['aheadloop daemon start', 'yerel servisi başlatın'],
      ['aheadloop init', 'aheadloop.json yazar; onaylamadan önce sorar'],
      ['aheadloop integration install claude-code', 'ya da codex, ya da generic'],
      ['claude', 'her zamanki gibi çalışın; ajan düzenledikçe kontroller çalışır'],
      ['aheadloop gate', 'şu anki kod için passed, failed, pending ya da unknown'],
    ],
    configTitle: 'aheadloop.json',
    configText:
      'Kontroller kodunuzun yanında durur. Bilinmeyen alanlar, döngüler ve geçersiz sınırlar hiçbir şey çalışmadan reddedilir. Çalışan, onaylanmış sürümdür: değişiklikler ancak onları inceleyip <code>aheadloop policy approve</code> çalıştırdığınızda geçerli olur. İsteğe bağlı <code>ci</code> bölümü, <code>aheadloop ci verify</code> için kapıyı belirler.',
    fieldsTitle: 'Kontrol başına alanlar',
    fields: [
      ['run', 'argüman listesi; siz çağırmadıkça kabuk yok (zorunlu)'],
      ['depends_on', 'aynı istekte önce geçmesi gereken kontroller'],
      ['required', 'varsayılan true; isteğe bağlı kontroller kapıyı asla düşürmez'],
      ['reuse', 'in_flight (varsayılan), none ya da uygun kontroller için result'],
      ['inputs', 'tanımlı kaynak girdileri; varsayılan tüm görüntü'],
      ['image', 'varsayılan defaults.image; digest ile sabitleyin'],
      ['network', 'none (varsayılan) ya da bridge'],
      ['timeout_seconds · cpus · memory_mb', 'sınırlar; varsayılan 600 sn, 2 CPU, 2048 MB'],
    ],
    cliTitle: 'Komutlar',
    cli: [
      ['daemon start | stop | status', 'yerel servisi başlatır, durdurur ya da durumunu gösterir'],
      ['init [--approve]', 'aheadloop.json oluşturur; yalnızca onay verilirse onaylar'],
      ['doctor', 'Docker’ı, servisi, politikayı ve ajan entegrasyonlarını kontrol eder'],
      [
        'integration list | install | status | uninstall',
        'claude-code ya da codex için hook’lar, ya da generic talimatlar',
      ],
      ['session start --agent NAME', 'bu çalışma alanı için bir oturum başlatır'],
      ['verify [--async]', 'çalışma alanının görüntüsünü alır ve doğrular'],
      ['wait · status · logs · feedback', 'bir isteği izler ve sonuçları okur'],
      ['gate [--wait]', 'şu anki çalışma alanı için kapıyı değerlendirir'],
      ['policy show | diff | history | approve', 'aheadloop.json’u inceler ve onaylar'],
      ['ci verify', 'checkout edilmiş commit’i doğrular; yalnızca CI kapısı geçerse 0 ile çıkar'],
      ['server start · worker start · remote status', 'dağıtık çalışma'],
      ['ui', 'yerel, salt okunur web konsolunu açar'],
    ],
  },

  roadmap: {
    description: 'Aheadloop’un bugün yaptıkları, henüz yapmadıkları ve sınırları.',
    eyebrow: 'Yol haritası',
    title: 'Bugün nerede.',
    lead: 'Aheadloop bir erken alfa (0.1.0-alpha.1): yapılandırma, CLI çıktısı ve saklanan durum alfa sürümleri arasında uyumsuz biçimde değişebilir. Bu sayfa, özellik listesinin dürüst hâli.',
    nowTitle: 'Bugün çalışanlar',
    now: [
      'Yerel servis ve CLI; yalnızca açıkça onaylanmış politika olarak çalışan, doğrulanmış aheadloop.json',
      'Değiştirilemez çalışma alanı görüntüleri ve sıkılaştırılmış Docker çalıştırma',
      'Ajanı gözeten adil zamanlama, geçersiz kılma, aynı anda çalışan aynı işlerin paylaşılması',
      'Tam içeriğe bağlı, güvenli tarafta kalan kapılar',
      'Claude Code ve Codex hook’ları; diğer CLI ajanları için talimatlar',
      'Yeniden doğrulamalı, isteğe bağlı sonuç yeniden kullanımı; tanımlı girdilerle artımlı kontroller',
      'Kontroller arası artifact’ler; Docker BuildKit ile konteyner imajı derleme',
      'Dağıtık mod: merkezî sunucu, uzak worker’lar, karşılıklı TLS, roller, organizasyonlar, ekipler, kotalar, worker havuzları ve denetim kaydı',
      'Kubernetes: Helm chart, kısıtlanmış Job olarak kontroller, isteğe bağlı rootless BuildKit derlemeleri',
      'CI: aheadloop ci verify; GitHub Actions, GitLab CI ve Jenkins için örnek iş akışları',
      'Salt okunur web konsolu (aheadloop ui)',
    ],
    notTitle: 'Henüz yok',
    not: [
      'CI sisteminden gelen kısa ömürlü kimlik bilgileri (ör. OIDC)',
      'Yayımlanmış bir CI action’ı ya da GitHub Checks API entegrasyonu',
      'Birden fazla sunucu kopyası; yüksek erişilebilirlik',
      'Kubernetes’te kalıcı bağımlılık önbellekleri ve image_from',
      'Windows',
    ],
    limitsTitle: 'Sınırlar',
    limits: [
      'Bağımsız mod yerel kullanıcıya güvenir: sizin adınıza çalışan bir ajan, politika onaylamak dahil sizin yapabildiğiniz her şeyi yapabilir.',
      'Dağıtık mod tek bir güvenilir organizasyon ve güvenilir worker’lar varsayar; ele geçirilmiş bir worker, üretmediği bir sonucu bildirebilir.',
      'Birbirine düşman kiracılar arasında yalıtım yok: konteynerler ve Pod’lar çekirdeği paylaşır.',
      'Kapı tek bir görüntü için kanıttır; dal korumasının ya da zorunlu durum kontrollerinin yerini tutmaz.',
      'Sonuç yeniden kullanımı, isteğe bağlı bir kontrolün girdileri için deterministik olduğu beyanınıza dayanır.',
      'Kubernetes yalnızca yerel bir kind kümesinde test edildi; GitLab CI ve Jenkins örnekleri bu sistemlerde doğrulanmadı.',
      'Erken alfa: erişilebilirlik ya da destek taahhüdü yok; Apache License 2.0.',
    ],
  },

  notFound: {
    title: 'Sayfa bulunamadı — Aheadloop',
    heading: 'Burada bir şey yok.',
    text: 'Aradığınız sayfa mevcut değil.',
    home: 'Başa dön',
  },
};
