package kitchen

// Слова подсказки Suggest. Фразы — через «|», звёздочка — начало слова. Порядок языков в строках: en, ru, uk, es, fil,
// id, el, ne, si, ar (английские названия техники в fil, id и el пишут как есть).
type suggestWord struct {
	label    string
	anywhere string // в названии и в шагах
	inName   string // только в названии: «Вафли» — блюдо, а «вафельное полотенце» и «подать с вафлями» в шагах — нет
}

var suggestWords = [][]suggestWord{
	// Чем греют.
	{
		{label: wordIgnore, anywhere: "dutch oven*|oven proof|oven safe|oven mitt*|baking soda|baking powder|no bake*|" +
			"запечат*|запечатуват*|horno holandes|අවන් හල*"},
		{label: Oven, anywhere: "oven|ovens|духов*|horno*|hornear|hornea|hornee*|hornead*|hurno*|pugon|ovennya|φουρν*|" +
			"ओभन*|अवन*|ओवन*|අවන්|අවන|අවනේ|අවනට|අවනෙන්|අවනය*|ඕවන*|ඔවන*|فرن|افران"}, // «අවන්හල» — ресторан, «فرنسي» — французский
		{label: wordBake, anywhere: "bake|baked|bakes|baking|sheet pan|" +
			"запек*|запеч*|выпек*|выпеч*|противен*|противн*|" +
			"запік*|запіч*|випік*|випеч*|деко|" +
			"ibake|maghurno|ihurno|inihurno*|ihuhurno|nakahurno|" +
			"बेक गर*|बेकिङ ट्रे*|බේක් කර*|බේකිං තැටි*|اخبز*|يخبز*|تخبز*|صينيه خبز",
			inName: "roast|roasted"},
		{label: AirFryer, anywhere: "air fryer*|airfryer*|air fry*|" +
			"аэрогрил*|аэрофритюр*|аэрофрай*|аерогрил*|аерофритюр*|мультипіч*|" +
			"freidora* de aire|freidora* sin aceite|penggoreng udara|αεροφριτεζ*|φριτεζ* αερος|" +
			"एयर फ्राय*|एयरफ्राय*|එයාර් ෆ්රය*|එයාර්ෆ්රය*|" +
			"قلايه هوائيه|قلايه هواء|مقلاه هوائيه|اير فراير"},
		{label: SlowCooker, anywhere: "slow cooker*|crock pot*|crockpot*|instant pot*|multicooker*|multi cooker*|" +
			"мультивар*|медленноварк*|повільноварк*|" +
			"olla* de coccion lenta|olla* lenta*|olla* programable*|" +
			"πολυμαγειρ*|χυτρα* αργου μαγειρεματος|" +
			"स्लो कुकर*|ස්ලෝ කුකර*|" +
			"طباخه بطيئه|طباخ بطيء|قدر بطيء|قدر طهي بطيء|قدر طهو بطيء|قدر طبخ بطيء|جهاز طهي بطيء"},
		// Вместе с «печь» («microwave oven»), иначе вторая половина названия — духовка.
		{label: wordMicrowave, anywhere: "microwave*|microwave oven*|oven microwave*|микроволнов*|мікрохвильов*|" +
			"microondas|horno microondas|horno de microondas|microwavenya|μικροκυματ*|φουρν* μικροκυματων|" +
			"माइक्रोवेभ*|माइक्रोवेव*|माइक्रोओभन*|माइक्रोवेभ ओभन*|माइक्रोवेभ ओवन*|माइक्रोवेभ अवन*|माइक्रोवेव ओभन*|माइक्रोवेव ओवन*|माइक्रोवेव अवन*|" +
			"මයික්රෝවේව*|මයික්රොවේව*|මයික්රෝවේව* අවන*|මයික්රොවේව* අවන*|" +
			"ميكروويف*|مايكروويف*|ميكرويف*|مايكرويف*|فرن ميكروويف*|فرن مايكروويف*|فرن ميكرويف*|فرن مايكرويف*"},
	},
	// Формы.
	{
		{label: wordIgnore, anywhere: "english muffin*"},
		{label: DeepDish, anywhere: "baking dish*|casserole dish*|ovenproof dish*|oven dish*|oven proof dish*|gratin dish*|lasagna dish*|lasagne dish*|" +
			"lasagna pan*|roasting tin*|roasting pan*|" +
			"форм* для запекан*|форм* для выпек*|форм* для выпечк*|форм* для лазан*|глубок* форм*|жаропрочн* форм*|огнеупорн* форм*|форм* для духовк*|" +
			"форм* для запікан*|форм* для випікан*|глибок* форм*|жароміцн* форм*|жаростійк* форм*|форм* для духовк*|" +
			"fuente* para horn*|fuente* de horn*|fuente* apta* para horn*|molde* para hornear|refractario*|bandeja* honda*|" +
			"pinggan tahan panas|wadah tahan panas|loyang dalam|" +
			"pyrex|πυρεξ|πυριμαχ* σκευ*|πυριμαχ* πιατ*|βαθυ ταψ*|" +
			"बेकिङ डिस*|बेकिङ डिश*|බේකිං ඩිෂ*|" +
			"طبق فرن|وعاء فرن|صينيه عميقه|صينيه فرن عميقه|بايركس|بيركس"},
		{label: wordForm, anywhere: "в форму|форму смаз*|смаз* форму|форму маслом|смажт* форму|змаст* форму|у форму"},
		{label: RoundDish, anywhere: "springform*|spring form*|round pan*|round tin*|round cake pan*|round cake tin*|cake tin*|cake pan*|" +
			"pie dish*|pie plate*|pie tin*|tart pan*|tart tin*|" +
			"кругл* форм*|разъемн* форм*|форм* для пирог*|форм* для торт*|форм* для тарт*|форм* для киша|" +
			"розємн* форм*|" +
			"molde* redondo*|molde* desmontable*|molde* para tarta*|molde* para pastel*|molde* de tarta*|tartera*|" +
			"loyang bulat|loyang bongkar pasang|loyang pai|" +
			"στρογγυλ* φορμ*|στρογγυλ* ταψ*|ταρτιερ*|φορμ* με σουστα|" +
			"गोलो टिन*|गोलो बेकिङ टिन*|केक टिन*|කේක් තැටි*|කේක් ටින*|රවුම් තැටි*|රවුම් බේකිං තැටි*|" +
			"قالب دائري|قالب كيك دائري|قالب كيك مستدير|صينيه دائريه|صينيه مستديره|قالب تارت"}, // «قالب كيك» бывает и длинной
		{label: LoafDish, anywhere: "loaf pan*|loaf tin*|bread pan*|bread tin*|" +
			"форм* для хлеб*|форм* для кекса|длинн* форм*|прямоугольн* форм*|хлебн* форм*|" +
			"форм* для хліб*|форм* для кексу|довг* форм*|прямокутн* форм*|" +
			"molde* de pan|molde* para pan|molde* rectangular*|molde* alargado*|molde* de plum cake|molde* para plum cake|" +
			"loyang roti|loyang loaf|" +
			"μακροστεν* φορμ*|φορμ* για ψωμι|φορμ* ψωμιου|" +
			"लोफ प्यान*|लोफ टिन*|लामो बेकिङ टिन*|පාන් තැටි*|පාන් ටින*|ලෝෆ් ටින*|" +
			"قالب خبز|قالب توست|قالب مستطيل|قالب كيك انجليزي"},
		{label: MuffinPan, anywhere: "muffin tin*|muffin pan*|muffin tray*|muffin mold*|muffin mould*|muffin cup*|cupcake tin*|cupcake pan*|" +
			"форм* для маффин*|форм* для кексов|формоч* для маффин*|формоч* для кекс*|" +
			"форм* для мафін*|форм* для кексів|формоч* для мафін*|" +
			"molde* para muffin*|molde* de muffin*|molde* para magdalena*|molde* de magdalena*|molde* para cupcake*|" +
			"cetakan muffin|loyang muffin|φορμ* για μαφιν*|φορμ* μαφιν*|φορμ* για cupcake*|" +
			"मफिन ट्रे*|मफिन टिन*|මෆින් තැටි*|قالب مافن|قوالب مافن|صينيه مافن|قالب كب كيك|قوالب كب كيك",
			inName: "muffin*|cupcake*|маффин*|мафін*|magdalena*|μαφιν*|मफिन*|මෆින*|مافن*"},
	},
	// Чем измельчают и взбивают. «Batidora» без уточнения — блендер, «mixer grinder» — блендер с чашей. «خلاط» — и
	// блендер, и миксер: молчим.
	{
		{label: wordIgnore, anywhere: "coffee grinder*|spice grinder*|pepper grinder*"},
		{label: MeatGrinder, anywhere: "meat grinder*|meat mincer*|mincer|mincers|мясоруб*|" +
			"picadora* de carne|moledora* de carne|molino* de carne|maquina* de picar|" +
			"gilingan ng karne|penggiling daging|gilingan daging|κρεατομηχαν*|μηχαν* κιμα|" +
			"मासु पिस्ने*|मिन्सर*|මස් අඹරන යන්ත්ර*|මස් අඹරනය*|මින්සර*|මීට් ග්රයින්ඩර*|" +
			// «مفرمه» сама по себе — и измельчитель овощей.
			"مفرمه لحم*|فرامه لحم*|لحم* مفرمه|لحم* في مفرمه|لحم* فرامه|لحم* في فرامه"},
		{label: Blender, anywhere: "blender*|mixer grinder*|liquidiser*|liquidizer*|блендер*|licuadora*|batidora*|batidora* de vaso|" +
			"μπλεντερ*|ब्लेन्डर*|ब्लेंडर*|मिक्सर ग्राइन्डर*|බ්ලෙන්ඩර*|මික්සර් ග්රයින්ඩර*|بلندر*"},
		{label: HandBlender, anywhere: "hand blender*|handheld blender*|hand held blender*|immersion blender*|stick blender*|" +
			"погружн* блендер*|ручн* блендер*|блендер* погружн*|занурювальн* блендер*|заглибн* блендер*|занурн* блендер*|" +
			"batidora* de mano|batidora* de inmersion|licuadora* de mano|licuadora* de inmersion|minipimer*|" +
			"blender tangan|ραβδομπλεντερ*|μπλεντερ χειρος|" +
			"ह्यान्ड ब्लेन्डर*|හෑන්ඩ් බ්ලෙන්ඩර*|අත් බ්ලෙන්ඩර*|" +
			"خلاط غاطس"},
		{label: FoodProcessor, anywhere: "food processor*|кухонн* комбайн*|комбайн*|" +
			"procesador* de alimentos|procesadora* de alimentos|robot de cocina|pengolah makanan|πολυκοφτ*|" +
			"फुड प्रोसेसर*|फूड प्रोसेसर*|ෆුඩ් ප්රොසෙසර*|محضره طعام|محضر طعام|معالج طعام"},
		{label: Mixer, anywhere: "mixer|mixers|hand mixer*|stand mixer*|electric mixer*|миксер*|міксер*|" +
			"batidora* electrica* de varillas|batidora* de varillas|amasadora*|batidora* amasadora*|mikser*|μιξερ*|" +
			"ह्यान्ड मिक्सर*|බීටර*|මික්සර*|مضرب كهربائي|مضرب بيض كهربائي|خفاقه كهربائيه|عجانه*"},
	},
	{
		{label: WaffleMaker, anywhere: "waffle maker*|waffle iron*|вафельниц*|gofrera*|waflera*|wafflera*|" +
			"cetakan wafel|pemanggang wafel|mesin wafel|βαφλιερ*|वाफल मेकर*|वाफल आइरन*|वफल मेकर*|වෆල් මේකර*|වොෆල් මේකර*|" +
			"جهاز وافل|صانعه وافل|ماكينه وافل|جهاز ويفل",
			inName: "waffle*|вафл*|gofre*|wafel*|βαφλ*|वाफल*|වෆල*|වොෆල*|وافل*"},
	},
	{
		{label: Steamer, anywhere: "steamer*|steaming basket*|steam basket*|пароварк*|vaporera*|" + // филиппинское «pasingawan» — и глагол: молчим
			"kukusan*|dandang*|panci kukus*|ατμομαγειρ*|स्टिमर*|स्टीमर*|ස්ටීමර*|ස්ටිමර*|" +
			"قدر بخار|جهاز بخار|طباخه بخار|قدر تبخير|سله تبخير|سله بخار"},
	},
}

// Правило сырого мяса (grindsMeat): мясо, признак готового, «перемолоть» и «измельчить» (только с прибором).
// «Baka» нет: по-филиппински это и говядина, и «может быть»; «говяжье мясо» поймает «karne».
const (
	suggestMeat = "beef|pork|lamb|veal|turkey|chicken|meat|fillet|fillets|salmon|" +
		"говядин*|свинин*|баранин*|телятин*|индейк*|индюш*|куриц*|курин*|мясо|мяса|мясом|филе|лосос*|" +
		"яловичин*|баранин*|індич*|курк*|куряч*|мясо|мяса|" +
		"carne|ternera|cerdo|cordero|pavo|pollo|res|salmon|karne|baboy|manok|daging|sapi|ayam|kalkun|" +
		"κρεασ|κρεατοσ|μοσχαρ*|χοιριν*|γαλοπουλ*|κοτοπουλ*|αρνι*|मासु*|कुखुरा*|මස්|කුකුල් මස්|හරක් මස්|" +
		"لحم*|لحوم|دجاج*|صدور|ديك"
	suggestCooked = "cooked|boiled|leftover|roasted|poached|shredded|варен*|отварн*|готов*|запеченн*|остатк*|" +
		"cocid*|hervid*|luto|lutong|nilaga*|pinakuluan*|matang|rebus|βρασμεν*|μαγειρεμεν*|उसिनेको|पकाएको|पाकेको|තැම්බූ|තම්බපු|උයපු|مسلوق*|مطبوخ*|مطهو*|مشوي*"
	suggestGrind = "grind|перемол*|перемел*|перемалыва*|смолоть|смелите|прокрут*|перекрут*|" +
		"змолоть|змеліть|moler|muele|muela|gilingin|menggiling|digiling|αλεστε|αλεθουμε|पिस्नु*|पिँध्नु*|අඹරන්න*|අඹරගන්න*|اطحن*|تطحن|يطحن|طحن|فرم"
	suggestChop = "mince|chop|pulse|blitz|blend|process|puree|измельч*|пропуст*|пробе*|пробить|пропускат*|подрібн*|" +
		"tritur*|pica|pique|picar|procesa*|iblend|haluskan|cincang|κοψτε|χτυπ*|πολτοποι*|افرم*|تفرم|يفرم"
)
