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
    how: 'Nasıl çalışır',
    use: 'Kullanım',
    start: 'Başlarken',
    docs: 'Dokümanlar',
    github: 'GitHub',
    product: 'Ürün',
    agents: 'Ajanlar',
    evidence: 'Kanıtlar',
    roadmap: 'Yol haritası',
    lang: 'Dil',
    theme: 'Renk temasını değiştir',
    menu: 'Menüyü aç',
    close: 'Menüyü kapat',
    by: 'by mihnk',
  },
  tags: {
    illustrative: 'Temsilî',
    observed: 'Gerçek ajanlarla gözlem',
    tested: 'Test edildi',
    fig: 'Şekil',
  },
  footer: {
    project: 'Bir <a href="https://mihnk.org">mihnk</a> projesi · Apache-2.0',
    releases: 'Sürümler',
    security: 'Güvenlik',
    pages: 'Sayfalar',
  },

  landing: {
    tag: '0.1.0-alpha.1 · erken alfa · Apache-2.0',
    title: 'Coding agent’lar için sürekli doğrulama.',
    lede: 'Aheadloop, agent çalışmaya devam ederken projenizin onaylı check’lerini çalışma alanının snapshot’ları üzerinde çalıştırır, hataları agent’a geri bildirir ve agent bitirmeden önce tek bir soruyu yanıtlar: tam olarak bu kod geçti mi?',
    install: '0.1.0-alpha.1’i kur',
    github: 'GitHub’da incele',
    facts: [
      'Self-hosted · macOS ve Linux',
      'Claude Code ve Codex hook’ları; diğer agent’lar CLI ile',
    ],
    video: 'Aheadloop’un Claude Code ile gerçek kaydı, 64 saniye',
    captions: 'English',
    badge: 'Gerçek kayıt · 64 sn · gerçek zamanlı',
    chaptersLabel: 'Bölümler',
    chapters: [
      ['9', '0:09', 'Check’ler arka planda başlar'],
      ['23', '0:23', 'Hata agent’a ulaşır'],
      ['41', '0:41', 'Agent verify çalıştırır'],
      ['51', '0:51', 'Son içerikte gate geçti'],
    ],
    fig1: 'Şekil 1 — Yayınlanmış alfa sürümü, Claude Code ile examples/go-monorepo üzerinde. Kontrollü demo: agent başlamadan önce libs/money içine bir hata yerleştirildi.',

    problemTag: 'Sorun',
    problemTitle: 'Agent “bitti” diyor. Kod geçti mi?',
    notes: [
      [
        'Check’ler çok geç çalışıyor.',
        'Klasik döngüde build ve testler commit ve push’tan sonra çalışır. O noktada agent çoktan ilerlemiştir.',
      ],
      [
        'Sonuçlar koddan kopuyor.',
        'Önceki bir düzenlemeye ait sonuç ya da doğrulamayı atlayan bir önbellek kısayolu, doğrulanmamış kodu doğrulanmış gibi gösterebilir.',
      ],
      [
        'Check’ler zayıflatılabilir.',
        'Agent, kendisini değerlendiren check’leri düzenleyebilir. Bir geçiş yalnızca geliştiricinin onayladığı policy altında sayılmalıdır.',
      ],
    ],
    quote:
      'Bir geçiş, tam olarak doğrulanan koda, onaylı policy altında ve bilinen bir ortamda geçerli olmalıdır.',
    aside:
      'Aheadloop’un uyguladığı kural budur. Bu sayfadaki her şey bundan çıkar: check’lerin ne zaman çalıştığı, neye bağlı olduğu ve nerede yürütüldüğü.',

    howTag: 'Nasıl çalışır',
    howTitle: 'Doğrulama agent’ın döngüsünün içine taşınır.',
    howLede:
      'Klasik döngü yine çalışır: commit, push, CI, review. Aheadloop buna değişiklik, check ve geri bildirimden oluşan bir iç döngü ekler; böylece agent, hiçbir şey çalışma alanından çıkmadan hatayı öğrenir.',
    loop: {
      agent: 'agent',
      commit: 'commit',
      push: 'push',
      ci: 'CI',
      review: 'review',
      merge: 'merge',
      change: 'değişiklik',
      feedback: 'geri bildirim',
      exit: 'check · geçen iç döngüden çıkar',
    },
    fig2: 'Şekil 2 — Klasik döngünün içindeki iç döngü. Yalnızca geçen bir check bu döngüden çıkar.',
    steps: [
      {
        title: 'Snapshot',
        chip: 'running',
        kind: 'run',
        text: 'Agent’ın düzenlemeleri durulduğunda çalışma alanı, commit edilmemiş dosyalar dahil, değişmez ve içerik adresli bir snapshot’a dönüşür. Agent çalışmaya devam ederken onaylı check’ler Docker’da başlar.',
        img: 'step1-console.jpg',
        w: 744,
        h: 324,
        cap: 'Kayıttan gerçek görüntü, 0:09 · gate pending, check’ler sürüyor',
      },
      {
        title: 'Geri bildirim',
        chip: 'failed',
        kind: 'fail',
        text: 'Zorunlu bir check başarısız olduğunda hook, agent hâlâ çalışırken bunu dosya ve satır bilgisiyle agent’a bildirir.',
        img: 'step2-log.jpg',
        w: 960,
        h: 140,
        cap: 'Kayıttan gerçek görüntü, 0:15 · test-money yerleştirilen hata nedeniyle başarısız',
      },
      {
        title: 'Verify',
        chip: 'reused + re-run',
        kind: '',
        text: 'Bitirmeden önce agent <code>aheadloop verify --session</code> çalıştırır. Komut, tam olarak mevcut içerik doğrulanana kadar bekler. Aynı iş paylaşılır, uygun ve geçmiş sonuçlar yeniden kullanılır.',
        img: 'step3-log.jpg',
        w: 960,
        h: 140,
        cap: 'Kayıttan gerçek görüntü, 0:35 · test-catalog yeniden kullanıldı, diğerleri yeniden çalıştı',
      },
      {
        title: 'Gate',
        chip: 'passed',
        kind: 'ok',
        text: 'Agent durduğunda gate, son snapshot için zorunlu check’leri değerlendirir: passed, failed, pending veya unknown. Şüphede kapalı kalır (fail closed).',
        img: 'step4-log.jpg',
        w: 960,
        h: 118,
        cap: 'Kayıttan gerçek görüntü, 0:45 · dört zorunlu check’in hepsi geçti',
      },
    ],
    idTag: 'Bir geçiş neye bağlıdır',
    idTitle: 'Bir sonuç yalnızca üretildiği kimlik için geçerlidir.',
    idText:
      'Herhangi bir parça değişirse önceki sonuç artık geçerli olmaz. Check’ler <code>aheadloop.json</code> dosyasının onaylı revizyonundan gelir; agent’ınkiler dahil düzenlemeler ancak <code>aheadloop policy diff</code> ve <code>aheadloop policy approve</code> sonrasında etkili olur.',
    identity: [
      'Proje',
      'Policy revizyonu',
      'Çözümlenmiş check tanımı',
      'Kaynak içerik',
      'Upstream check’ler',
      'Kullanılan artifact’ler',
      'Executor profili ve image digest',
      'Platform ve runtime',
    ],

    useTag: 'Kendi altyapınızda kullanın',
    useTitle: 'Dizüstünden cluster’a tek motor.',
    useLede:
      'Makinenizdeki daemon ile merkezi sunucu aynı doğrulama motorunu çalıştırır. Değişen, check’lerin nereden istendiği ve nerede yürütüldüğüdür.',
    mapLabel:
      'Agent’lar ve CI, Aheadloop motoruna istek gönderir; motor check’leri yerel Docker’da, uzak worker’larda veya Kubernetes Job’larında çalıştırır.',
    from: 'İstekler buradan gelir',
    fromNodes: [
      ['Claude Code', 'hooks'],
      ['Codex', 'hooks'],
      ['Diğer CLI agent’lar', 'AGENTS.md'],
      ['CI job', 'ci verify'],
    ],
    engine: [
      ['Onaylı policy', 'policy approve'],
      ['Snapshot ve kimlik', 'içerik adresli'],
      ['Zamanlama ve yeniden kullanım', 'paylaşılan iş'],
      ['Gate', 'fail closed'],
    ],
    engineCap: 'daemon (Unix socket) veya merkezi sunucu',
    runOn: 'Check’ler burada çalışır',
    runNodes: [
      ['Yerel Docker', 'standalone'],
      ['Uzak Docker worker’lar', 'mTLS'],
      ['BuildKit', 'image build'],
      ['Kubernetes Job’ları', 'restricted'],
    ],
    fig3: 'Şekil 3 — Sistem haritası. Belgelenmiş bileşenlerin temsilî diyagramı; bkz. docs/architecture.',
    modes: [
      {
        who: 'Bireysel geliştiriciler',
        title: 'Yerel sürekli doğrulama',
        text: 'Makinenizdeki bir daemon check’leri yerel Docker’da çalıştırır. Agent’ınız için hook’ları kurun ve çalışmaya devam edin; konsol her snapshot’ı ve gate’i gösterir.',
        code: ['$ aheadloop daemon start', '$ aheadloop integration install claude-code'],
        links: [['Başlarken →', 'getting-started.md']],
      },
      {
        who: 'Mühendislik ekipleri',
        title: 'Ortak doğrulama altyapısı',
        text: 'Ekip için motoru merkezi bir sunucu çalıştırır. İstemcilerde Docker gerekmez; check’ler mutual TLS üzerinden uzak Docker worker’larda çalışır; organizasyonlar, ekipler, kotalar, worker havuzları ve denetim geçmişi dahildir.',
        code: ['# tek güvenilir organizasyon, tek sunucu', '# uzak worker’lar, korumalı atamalar'],
        links: [['Dağıtık kurulum →', 'distributed-deployment.md']],
      },
      {
        who: 'Platform ekipleri',
        title: 'Kubernetes ve CI',
        text: 'Sunucu için bir Helm chart ve check’leri kısıtlı (restricted) Job olarak çalıştıran bir executor; isteğe bağlı rootless BuildKit ve Prometheus metrikleri. CI’da checkout edilen commit’in kendisi doğrulanır; geliştirme sonuçları yalnızca güvenli olduğu kanıtlanabildiğinde yeniden kullanılır.',
        code: ['$ aheadloop ci verify --project payments'],
        links: [
          ['Kubernetes →', 'kubernetes.md'],
          ['CI →', 'ci.md'],
        ],
      },
    ],

    startTag: 'Başlarken',
    startTitle: 'Makinenizde tek bir projeyle başlayın.',
    startText:
      'macOS veya Linux, Docker; git önerilir. Root yetkisi gerekmez. Windows desteklenmez.',
    download: '0.1.0-alpha.1’i indir',
    walkthrough: 'Adım adım kılavuz',
    startSteps: [
      [
        'Bir sürüm kurun',
        'Platformunuza uygun arşivi ve SHA256SUMS dosyasını indirin, doğrulayın, INSTALL.md’yi izleyin.',
      ],
      [
        'Policy’yi yazın ve onaylayın',
        '<code>aheadloop init</code>, aheadloop.json dosyasını yazar ve onaylamadan önce sorar.',
      ],
      [
        'Agent’ınızı bağlayın',
        'Claude Code veya Codex için projeye özel hook’lar ya da diğer CLI agent’lar için bir talimat bloğu.',
      ],
    ],
    quick: [
      '$ cd your-project',
      '$ aheadloop daemon start',
      '# aheadloop.json yazar; onaylamadan önce sorar',
      '$ aheadloop init',
      '$ aheadloop integration install claude-code',
      '# salt okunur konsol: http://127.0.0.1:7420',
      '$ aheadloop ui',
    ],

    limitsTag: 'Durum ve sınırlar',
    limitsTitle: 'İddia etmedikleri.',
    limitsLink: 'Güvenlik varsayımları →',
    limits: [
      'Erken alfa. Alfa sürümleri arasında uyumsuz değişiklikler bekleyin.',
      'Standalone mod yerel kullanıcıya güvenir. Onay, policy’nin sessizce değişmesini önler; aynı kullanıcıyla bilerek çalışan bir süreci değil.',
      'Dağıtık mod tek bir güvenilir organizasyon ve tek bir sunucu varsayar. Ele geçirilmiş bir worker, kendisinin üretmediği bir sonucu bildirebilir. Yüksek erişilebilirlik yoktur.',
      'Kötü niyetli çok kiracılı (multi-tenant) izolasyon iddia edilmez. Container’lar ve Pod’lar aynı kernel’i paylaşır.',
      'Bir gate, tek bir snapshot için kanıttır. Branch protection’ın, zorunlu CI status check’lerinin veya code review’un yerini tutmaz.',
    ],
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

    archTag: 'Mimari',
    archTitle: 'Her modda aynı motor. Yalnızca kenarlar değişir.',
    archNote:
      'Belgelenmiş bileşenlerin temsilî diyagramları. Kaynaklar: README, docs/distributed-deployment.md, docs/kubernetes.md, docs/ci.md.',
    archPanels: {
      standalone: {
        title: 'Standalone',
        who: 'Bireysel geliştiriciler',
        zone: 'Geliştirici makinesi',
        agent: ['Claude Code veya Codex', 'düzenlemelerden sonra ve durunca hook’lar'],
        toDaemon: 'hook’lar · Unix socket',
        daemon: ['daemon', 'policy · snapshot’lar · gate'],
        runs: 'çalıştırır',
        docker: ['Yerel Docker', 'her check için sıkılaştırılmış container'],
        serves: 'sunar',
        ui: ['aheadloop ui', 'salt okunur konsol · 127.0.0.1:7420'],
        notes: [
          'Her şey tek makinede; daemon yerel kullanıcıya güvenir.',
          'Check’ler değişmez snapshot’larda çalışır; sonraki düzenlemeler çalışan bir check’i etkileyemez.',
          'Agent’lar policy onaylamamalıdır; onay bir geliştirici eylemidir.',
        ],
      },
      team: {
        title: 'Ekip sunucusu',
        who: 'Mühendislik ekipleri',
        clients: 'Geliştirici makineleri',
        client: ['Agent + aheadloop istemcisi', 'Docker gerekmez'],
        mtls: 'mTLS',
        serverZone: 'Sunucu',
        server: ['server', 'aynı motor · organizasyonlar, ekipler, kotalar, havuzlar, denetim'],
        fenced: 'korumalı, mTLS',
        pools: 'Worker havuzları',
        worker: 'Docker worker',
        buildkit: 'BuildKit build’leri',
        notes: [
          'Tek bir merkezi sunucu, her istemci için aynı motoru çalıştırır.',
          'Worker’lar kimlik doğrulamalı ve korumalıdır; ele geçirilmiş bir worker yine de üretmediği bir sonucu bildirebilir.',
          'Tek güvenilir organizasyon, tek sunucu, yüksek erişilebilirlik yok.',
        ],
      },
      kube: {
        title: 'Kubernetes',
        who: 'Platform ekipleri',
        zone: 'Kubernetes cluster · Helm chart deploy/helm/aheadloop',
        server: ['server', 'StatefulSet · tek replika · PVC'],
        mtls: 'mTLS',
        executor: ['Kubernetes executor', 'Deployment · yalnızca yürütme namespace’lerinde Role'],
        creates: 'oluşturur',
        jobs: ['Check Job’ları', 'aheadloop-exec · Pod Security restricted'],
        buildkit: ['BuildKit Job’ları', 'isteğe bağlı · rootless · aheadloop-build'],
        metrics: 'metrikler',
        prometheus: ['Prometheus', 'isteğe bağlı metrikler'],
        others: ['Başka host’lardaki Docker worker’lar', 'aynı sunucuya kaydolabilir'],
        notes: [
          'Check’ler, Pod Security restricted olan bir namespace’te Job olarak çalışır.',
          'Yerel, üç düğümlü bir kind cluster’ında test edildi; yönetilen cluster’lar henüz test edilmedi.',
          'Container’lar ve Pod’lar aynı kernel’i paylaşır: kötü niyetli çok kiracılı izolasyon değildir.',
        ],
      },
      ci: {
        title: 'CI',
        who: 'Platform ekipleri',
        job: 'CI job',
        checkout: ['git checkout', 'HEAD: commit ve tam ağaç'],
        verify: ['aheadloop ci verify --project payments', 'proje CI yapılandırmasında sabit'],
        claim: 'commit iddiası',
        gateZone: 'Sunucu veya yerel daemon',
        gate: ['CI gate', 'snapshot commit ile aynı olmalı'],
        dev: ['Geliştirme sonuçları', 'yalnızca güvenli olduğu kanıtlanınca yeniden kullanılır'],
        exit: 'yalnızca geçerse exit 0',
        pipeline: ['Pipeline', 'exit code · JSON rapor · Markdown özet'],
        notes: [
          'Checkout edilen commit’in kendisini projenin CI gate’i altında doğrular.',
          'Başka bir projeyi adlandıran checkout reddedilir.',
          'Bir gate tek bir snapshot için kanıttır; branch protection’ı ve zorunlu CI check’lerini koruyun.',
        ],
      },
    },
    archLegend: ['güven veya dağıtım sınırı', 'istek veya yürütme yolu', 'önce okunacak not'],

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
