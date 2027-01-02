package mail

import (
	"regexp"

	"strings"

	"github.com/iRavenIO/odin/pkg/mailcode"
)

// Test is the mail that tests the settings.
const Test = "yggdrasil/test"

const alertMail = "yggdrasil/alert"

// Text is a subject and a plain text with their variables.
type Text struct{ Subject, Text string }

type builtin struct {
	required []string
	texts    map[string]Text // by language: en, nl, de, fr
}

// rules are what a mail holds beyond its text.
type rules struct {
	// codes are the closed lists: a value of such a variable that is not in its list makes the request invalid.
	codes map[string][]string
	// lines are the variables that are one line of at most so many characters. Such a value may be empty. In the
	// built-in text it is a paragraph of its own, so that the mail reads well without it.
	lines map[string]int
	// forms are the variables with a form of their own: a value that has another one makes the request invalid.
	forms map[string]*regexp.Regexp
	// plain is a mail that no front end has a template for: the built-in text is the mail.
	plain bool
}

// longestName is how long the name of a schedule may be in a mail.
const longestName = 120

// A day is written the same in every language, and a count is a whole number of at least 2.
var (
	dayForm   = regexp.MustCompile(`^\d{4}-(0[1-9]|1[0-2])-(0[1-9]|[12]\d|3[01])$`)
	countForm = regexp.MustCompile(`^([2-9]|[1-9]\d{1,5})$`)
)

// builtins says, for each mail, what must appear in it and what is sent when its
// template cannot be used.
var builtins = map[string]builtin{
	"draupnir/signin_code": {[]string{"code"}, map[string]Text{
		"en": {"Your sign-in code", "Your code to sign in to {{client_name}} at {{brand_name}} is {{code}}\n\nIf you did not ask for it, ignore this message."},
		"nl": {"Uw inlogcode", "Uw code om in te loggen bij {{client_name}} via {{brand_name}} is {{code}}\n\nHebt u hier niet om gevraagd, negeer dan dit bericht."},
		"de": {"Ihr Anmeldecode", "Ihr Code für die Anmeldung bei {{client_name}} über {{brand_name}} lautet {{code}}\n\nWenn Sie ihn nicht angefordert haben, ignorieren Sie diese Nachricht."},
		"fr": {"Votre code de connexion", "Votre code pour vous connecter à {{client_name}} sur {{brand_name}} est {{code}}\n\nSi vous ne l'avez pas demandé, ignorez ce message."},
	}},
	"draupnir/verify_email": {[]string{"link"}, map[string]Text{
		"en": {"Confirm your email address", "Open this link to confirm your email address for {{brand_name}}:\n\n{{link}}"},
		"nl": {"Bevestig uw e-mailadres", "Open deze link om uw e-mailadres voor {{brand_name}} te bevestigen:\n\n{{link}}"},
		"de": {"Bestätigen Sie Ihre E-Mail-Adresse", "Öffnen Sie diesen Link, um Ihre E-Mail-Adresse für {{brand_name}} zu bestätigen:\n\n{{link}}"},
		"fr": {"Confirmez votre adresse e-mail", "Ouvrez ce lien pour confirmer votre adresse e-mail pour {{brand_name}} :\n\n{{link}}"},
	}},
	"draupnir/reset_password": {[]string{"link"}, map[string]Text{
		"en": {"Reset your password", "Open this link to choose a new password for {{brand_name}}:\n\n{{link}}\n\nIf you did not ask for it, ignore this message."},
		"nl": {"Stel uw wachtwoord opnieuw in", "Open deze link om een nieuw wachtwoord voor {{brand_name}} te kiezen:\n\n{{link}}\n\nHebt u hier niet om gevraagd, negeer dan dit bericht."},
		"de": {"Setzen Sie Ihr Passwort zurück", "Öffnen Sie diesen Link, um ein neues Passwort für {{brand_name}} zu wählen:\n\n{{link}}\n\nWenn Sie das nicht angefordert haben, ignorieren Sie diese Nachricht."},
		"fr": {"Réinitialisez votre mot de passe", "Ouvrez ce lien pour choisir un nouveau mot de passe pour {{brand_name}} :\n\n{{link}}\n\nSi vous ne l'avez pas demandé, ignorez ce message."},
	}},
	"draupnir/account_changed": {[]string{"what"}, map[string]Text{
		"en": {"Your account was changed", "This was changed in your account at {{brand_name}}: {{what}}\n\nIf it was not you, contact your administrator."},
		"nl": {"Uw account is gewijzigd", "Dit is gewijzigd in uw account bij {{brand_name}}: {{what}}\n\nWas u dit niet, neem dan contact op met uw beheerder."},
		"de": {"Ihr Konto wurde geändert", "Dies wurde in Ihrem Konto bei {{brand_name}} geändert: {{what}}\n\nWenn Sie das nicht waren, wenden Sie sich an Ihren Administrator."},
		"fr": {"Votre compte a été modifié", "Voici ce qui a changé dans votre compte sur {{brand_name}} : {{what}}\n\nSi ce n'était pas vous, contactez votre administrateur."},
	}},
	"draupnir/invite_user": {[]string{"link"}, map[string]Text{
		"en": {"You are invited", "You are invited to {{brand_name}}. Open this link to register:\n\n{{link}}"},
		"nl": {"U bent uitgenodigd", "U bent uitgenodigd voor {{brand_name}}. Open deze link om u te registreren:\n\n{{link}}"},
		"de": {"Sie sind eingeladen", "Sie sind zu {{brand_name}} eingeladen. Öffnen Sie diesen Link, um sich zu registrieren:\n\n{{link}}"},
		"fr": {"Vous êtes invité", "Vous êtes invité à rejoindre {{brand_name}}. Ouvrez ce lien pour vous inscrire :\n\n{{link}}"},
	}},
	"draupnir/access_request": {[]string{"link"}, map[string]Text{
		"en": {"A request to see your data", "A member of {{brand_name}} asks to see your data. Open this link to answer:\n\n{{link}}"},
		"nl": {"Een verzoek om uw gegevens te zien", "Een lid van {{brand_name}} vraagt uw gegevens te mogen zien. Open deze link om te antwoorden:\n\n{{link}}"},
		"de": {"Anfrage zur Einsicht in Ihre Daten", "Ein Mitglied von {{brand_name}} möchte Ihre Daten einsehen. Öffnen Sie diesen Link, um zu antworten:\n\n{{link}}"},
		"fr": {"Une demande d'accès à vos données", "Un membre de {{brand_name}} demande à voir vos données. Ouvrez ce lien pour répondre :\n\n{{link}}"},
	}},
	"yggdrasil/invite_member": {[]string{"link", "role"}, map[string]Text{
		"en": {"You are invited to the console", "You are invited to {{brand_name}} with the role {{role}}. Open this link to accept:\n\n{{link}}"},
		"nl": {"U bent uitgenodigd voor de console", "U bent uitgenodigd voor {{brand_name}} met de rol {{role}}. Open deze link om te accepteren:\n\n{{link}}"},
		"de": {"Sie sind zur Konsole eingeladen", "Sie sind zu {{brand_name}} mit der Rolle {{role}} eingeladen. Öffnen Sie diesen Link, um anzunehmen:\n\n{{link}}"},
		"fr": {"Vous êtes invité à la console", "Vous êtes invité à rejoindre {{brand_name}} avec le rôle {{role}}. Ouvrez ce lien pour accepter :\n\n{{link}}"},
	}},
	// In English only, so that the frame and the sentences for the values are in one language.
	"yggdrasil/alert": {[]string{"alert_key", "link"}, map[string]Text{
		"en": {"Alert: {{alert_key}}", "{{brand_name}} raised an alert.\n\n{{alert_key}}\n\nSeverity: {{severity}}\n" +
			"Began: {{started_at}}\nAbout: {{about}}\nAmount: {{amount}}\nLimit: {{limit}}\n\nSee:\n\n{{link}}"},
	}},
	"dagr/run_ended": {[]string{"outcome", "link"}, map[string]Text{
		"en": {"A scheduled run ended", "A scheduled run at {{brand_name}} ended.\n\n{{name}}{{outcome}}\n\nSee:\n\n{{link}}"},
		"nl": {"Een geplande run is afgelopen", "Een geplande run bij {{brand_name}} is afgelopen.\n\n{{name}}{{outcome}}\n\nZie:\n\n{{link}}"},
		"de": {"Ein geplanter Lauf ist beendet", "Ein geplanter Lauf bei {{brand_name}} ist beendet.\n\n{{name}}{{outcome}}\n\nSiehe:\n\n{{link}}"},
		"fr": {"Une exécution planifiée est terminée", "Une exécution planifiée sur {{brand_name}} est terminée.\n\n{{name}}{{outcome}}\n\nVoir :\n\n{{link}}"},
	}},
	"dagr/not_started": {[]string{"reason", "link"}, map[string]Text{
		"en": {"A scheduled run did not start", "A scheduled run at {{brand_name}} did not start.\n\n{{name}}{{reason}}\n\nSee:\n\n{{link}}"},
		"nl": {"Een geplande run is niet gestart", "Een geplande run bij {{brand_name}} is niet gestart.\n\n{{name}}{{reason}}\n\nZie:\n\n{{link}}"},
		"de": {"Ein geplanter Lauf wurde nicht gestartet", "Ein geplanter Lauf bei {{brand_name}} wurde nicht gestartet.\n\n{{name}}{{reason}}\n\nSiehe:\n\n{{link}}"},
		"fr": {"Une exécution planifiée n'a pas démarré", "Une exécution planifiée sur {{brand_name}} n'a pas démarré.\n\n{{name}}{{reason}}\n\nVoir :\n\n{{link}}"},
	}},
	"dagr/schedule_held": {[]string{"reason", "link"}, map[string]Text{
		"en": {"A schedule is on hold", "A schedule at {{brand_name}} is on hold. It starts no run until somebody resumes it.\n\n" +
			"{{name}}{{reason}}\n\nSee:\n\n{{link}}"},
		"nl": {"Een schema is gepauzeerd", "Een schema bij {{brand_name}} is gepauzeerd. Het start geen run totdat iemand het hervat.\n\n" +
			"{{name}}{{reason}}\n\nZie:\n\n{{link}}"},
		"de": {"Ein Zeitplan ist angehalten", "Ein Zeitplan bei {{brand_name}} ist angehalten. Er startet keinen Lauf, bis ihn jemand fortsetzt.\n\n" +
			"{{name}}{{reason}}\n\nSiehe:\n\n{{link}}"},
		"fr": {"Une planification est suspendue", "Une planification sur {{brand_name}} est suspendue. Elle ne démarre aucune exécution tant que " +
			"personne ne la reprend.\n\n{{name}}{{reason}}\n\nVoir :\n\n{{link}}"},
	}},
	"dagr/confirm_due": {[]string{"date", "link"}, map[string]Text{
		"en": {"A schedule needs to be confirmed", "Confirm by {{date}} that a schedule at {{brand_name}} is still needed. Without that it is put on hold and starts no run.\n\n" +
			"{{name}}Confirm:\n\n{{link}}"},
		"nl": {"Een schema moet worden bevestigd", "Bevestig uiterlijk op {{date}} dat een schema bij {{brand_name}} nog nodig is. Anders wordt het gepauzeerd en start het geen run.\n\n" +
			"{{name}}Bevestigen:\n\n{{link}}"},
		"de": {"Ein Zeitplan muss bestätigt werden", "Bestätigen Sie bis zum {{date}}, dass ein Zeitplan bei {{brand_name}} noch gebraucht wird. Sonst wird er angehalten und startet keinen Lauf.\n\n" +
			"{{name}}Bestätigen:\n\n{{link}}"},
		"fr": {"Une planification doit être confirmée", "Confirmez au plus tard le {{date}} qu'une planification sur {{brand_name}} est encore nécessaire. Sinon, elle sera suspendue et ne démarrera aucune exécution.\n\n" +
			"{{name}}Confirmer :\n\n{{link}}"},
	}},
	"dagr/several": {[]string{"count", "link"}, map[string]Text{
		"en": {"Several messages about your schedules", "There are {{count}} new messages about your schedules at {{brand_name}}. They are joined here into one mail.\n\nSee:\n\n{{link}}"},
		"nl": {"Meerdere berichten over uw schema's", "Er zijn {{count}} nieuwe berichten over uw schema's bij {{brand_name}}. Ze zijn hier samengevoegd in één e-mail.\n\nZie:\n\n{{link}}"},
		"de": {"Mehrere Nachrichten zu Ihren Zeitplänen", "Es gibt {{count}} neue Nachrichten zu Ihren Zeitplänen bei {{brand_name}}. Sie sind hier in einer E-Mail zusammengefasst.\n\nSiehe:\n\n{{link}}"},
		"fr": {"Plusieurs messages sur vos planifications", "Il y a {{count}} nouveaux messages sur vos planifications sur {{brand_name}}. Ils sont réunis ici en un seul e-mail.\n\nVoir :\n\n{{link}}"},
	}},
	Test: {nil, map[string]Text{
		"en": {"Test of the mail settings", "This message was sent to test the mail settings of your installation. There is nothing you have to do."},
		"nl": {"Test van de e-mailinstellingen", "Dit bericht is verstuurd om de e-mailinstellingen van uw installatie te testen. U hoeft niets te doen."},
		"de": {"Test der E-Mail-Einstellungen", "Diese Nachricht wurde gesendet, um die E-Mail-Einstellungen Ihrer Installation zu testen. Sie müssen nichts tun."},
		"fr": {"Test des paramètres de messagerie", "Ce message a été envoyé pour tester les paramètres de messagerie de votre installation. Vous n'avez rien à faire."},
	}},
}

// builtinRules are the rules of the mails that have some. Three of Dagr's hold a code and the name of a schedule.
var builtinRules = map[string]rules{
	"dagr/run_ended":     {codes: map[string][]string{"outcome": mailcode.DagrOutcomes}, lines: map[string]int{"name": longestName}, plain: true},
	"dagr/not_started":   {codes: map[string][]string{"reason": mailcode.DagrReasons}, lines: map[string]int{"name": longestName}, plain: true},
	"dagr/schedule_held": {codes: map[string][]string{"reason": mailcode.DagrReasons}, lines: map[string]int{"name": longestName}, plain: true},
	"dagr/confirm_due":   {forms: map[string]*regexp.Regexp{"date": dayForm}, lines: map[string]int{"name": longestName}, plain: true},
	"dagr/several":       {forms: map[string]*regexp.Regexp{"count": countForm}, plain: true},
}

// builtinWords are the sentences the built-in texts have for values, so that a mail can be read without a front
// end. A key of an alert that is not here, such as that of a rule a member made, stays as it is.
var builtinWords = map[string]words{
	alertMail: {
		"alert_key": {
			"huginn.ceiling.warn":       "A spending ceiling is nearly reached.",
			"huginn.ceiling.reached":    "A spending ceiling is reached. Calls under it are refused.",
			"huginn.route.unhealthy":    "A route to a model is failing.",
			"huginn.model.unavailable":  "A model is not available.",
			"huginn.provider.auth":      "A provider refused its key.",
			"huginn.price.missing":      "A model has no price, so its use is not counted in money.",
			"huginn.catalogue.large":    "The catalogue of models has grown large.",
			"huginn.meter.rebuilding":   "The usage counts are being rebuilt.",
			"saga.evals.budget":         "Judges and experiments reached their spending ceiling.",
			"saga.ingest.behind":        "The record of traces is behind.",
			"saga.ingest.dropped":       "Some traces were dropped.",
			"odin.mail.template_broken": "A mail template is broken. A plain text was sent instead.",
			"odin.webhook.disabled":     "A webhook was switched off.",
		},
		"severity": {"info": "For information", "warning": "Warning", "critical": "Critical"},
	},
}

// dagrOutcomes and dagrReasons are the sentences for the codes of Dagr's mails, by language. None says what an agent
// was asked or what it answered.
var dagrOutcomes = map[string]map[string]string{
	"en": {
		"completed":      "The run completed.",
		"failed":         "The run failed.",
		"stopped":        "The run was stopped.",
		"ceiling":        "The run reached its spending ceiling and was stopped.",
		"ceiling_shared": "A spending ceiling that the run shares with others was reached, and the run was stopped.",
		"no_ceiling":     "The run was ended because its spending ceiling was not in force.",
		"unknown":        "How the run ended is not known.",
	},
	"nl": {
		"completed":      "De run is voltooid.",
		"failed":         "De run is mislukt.",
		"stopped":        "De run is gestopt.",
		"ceiling":        "De run heeft zijn uitgavenplafond bereikt en is gestopt.",
		"ceiling_shared": "Een uitgavenplafond dat de run met andere deelt is bereikt, en de run is gestopt.",
		"no_ceiling":     "De run is beëindigd omdat zijn uitgavenplafond niet van kracht was.",
		"unknown":        "Hoe de run is afgelopen, is niet bekend.",
	},
	"de": {
		"completed":      "Der Lauf wurde abgeschlossen.",
		"failed":         "Der Lauf ist fehlgeschlagen.",
		"stopped":        "Der Lauf wurde gestoppt.",
		"ceiling":        "Der Lauf hat seine Ausgabenobergrenze erreicht und wurde gestoppt.",
		"ceiling_shared": "Eine Ausgabenobergrenze, die der Lauf mit anderen teilt, wurde erreicht, und der Lauf wurde gestoppt.",
		"no_ceiling":     "Der Lauf wurde beendet, weil seine Ausgabenobergrenze nicht in Kraft war.",
		"unknown":        "Wie der Lauf geendet hat, ist nicht bekannt.",
	},
	"fr": {
		"completed":      "L'exécution s'est terminée normalement.",
		"failed":         "L'exécution a échoué.",
		"stopped":        "L'exécution a été arrêtée.",
		"ceiling":        "L'exécution a atteint son plafond de dépenses et a été arrêtée.",
		"ceiling_shared": "Un plafond de dépenses que l'exécution partage avec d'autres a été atteint, et l'exécution a été arrêtée.",
		"no_ceiling":     "L'exécution a été interrompue parce que son plafond de dépenses n'était pas en vigueur.",
		"unknown":        "On ne sait pas comment l'exécution s'est terminée.",
	},
}

var dagrReasons = map[string]map[string]string{
	"en": {
		"no_keeper":    "Nobody keeps this schedule any more.",
		"owner_away":   "The account of its owner is suspended.",
		"failing":      "Three runs in a row failed or were stopped.",
		"not_starting": "Three times in a row no run started.",
		"no_ceiling":   "A run was ended because its spending ceiling was not in force.",
		"changed":      "The schedule was changed before the run could start.",
		"restored":     "The installation was restored from a backup, so a person has to look at the schedule first.",
		"late":         "The run could not start in time.",
		"key_service":  "What the schedule does could not be opened, because the key service did not answer.",
		"runs_a_day":   "The schedule reached its number of runs for a day.",
		"day_bound":    "The schedule reached its spending bound for a day.",
		"no_bound":     "No spending bound for all schedules is set.",
		"no_room":      "Too many scheduled runs were running at the same time.",
		"refused":      "The service that runs agents refused the start.",
		"confirm_due":  "Nobody confirmed in time that the schedule is still needed.",
	},
	"nl": {
		"no_keeper":    "Niemand beheert dit schema nog.",
		"owner_away":   "Het account van de eigenaar is geschorst.",
		"failing":      "Drie runs achter elkaar zijn mislukt of gestopt.",
		"not_starting": "Drie keer achter elkaar is er geen run gestart.",
		"no_ceiling":   "Een run is beëindigd omdat zijn uitgavenplafond niet van kracht was.",
		"changed":      "Het schema is gewijzigd voordat de run kon starten.",
		"restored":     "De installatie is hersteld vanuit een back-up, dus iemand moet eerst naar het schema kijken.",
		"late":         "De run kon niet op tijd starten.",
		"key_service":  "Wat het schema doet kon niet worden geopend, omdat de sleuteldienst niet antwoordde.",
		"runs_a_day":   "Het schema heeft zijn aantal runs voor een dag bereikt.",
		"day_bound":    "Het schema heeft zijn uitgavengrens voor een dag bereikt.",
		"no_bound":     "Er is geen uitgavengrens voor alle schema's ingesteld.",
		"no_room":      "Er liepen te veel geplande runs tegelijk.",
		"refused":      "De dienst die agents uitvoert heeft de start geweigerd.",
		"confirm_due":  "Niemand heeft op tijd bevestigd dat het schema nog nodig is.",
	},
	"de": {
		"no_keeper":    "Niemand betreut diesen Zeitplan mehr.",
		"owner_away":   "Das Konto des Eigentümers ist gesperrt.",
		"failing":      "Drei Läufe in Folge sind fehlgeschlagen oder wurden gestoppt.",
		"not_starting": "Dreimal in Folge wurde kein Lauf gestartet.",
		"no_ceiling":   "Ein Lauf wurde beendet, weil seine Ausgabenobergrenze nicht in Kraft war.",
		"changed":      "Der Zeitplan wurde geändert, bevor der Lauf starten konnte.",
		"restored":     "Die Installation wurde aus einer Sicherung wiederhergestellt, daher muss zuerst jemand den Zeitplan prüfen.",
		"late":         "Der Lauf konnte nicht rechtzeitig starten.",
		"key_service":  "Was der Zeitplan tut, konnte nicht geöffnet werden, weil der Schlüsseldienst nicht antwortete.",
		"runs_a_day":   "Der Zeitplan hat seine Anzahl von Läufen für einen Tag erreicht.",
		"day_bound":    "Der Zeitplan hat seine Ausgabengrenze für einen Tag erreicht.",
		"no_bound":     "Es ist keine Ausgabengrenze für alle Zeitpläne festgelegt.",
		"no_room":      "Es liefen zu viele geplante Läufe gleichzeitig.",
		"refused":      "Der Dienst, der Agenten ausführt, hat den Start abgelehnt.",
		"confirm_due":  "Niemand hat rechtzeitig bestätigt, dass der Zeitplan noch gebraucht wird.",
	},
	"fr": {
		"no_keeper":    "Plus personne ne gère cette planification.",
		"owner_away":   "Le compte de son propriétaire est suspendu.",
		"failing":      "Trois exécutions de suite ont échoué ou ont été arrêtées.",
		"not_starting": "Trois fois de suite, aucune exécution n'a démarré.",
		"no_ceiling":   "Une exécution a été interrompue parce que son plafond de dépenses n'était pas en vigueur.",
		"changed":      "La planification a été modifiée avant que l'exécution puisse démarrer.",
		"restored":     "L'installation a été restaurée à partir d'une sauvegarde ; quelqu'un doit donc d'abord vérifier la planification.",
		"late":         "L'exécution n'a pas pu démarrer à temps.",
		"key_service":  "Ce que fait la planification n'a pas pu être ouvert, car le service de clés ne répondait pas.",
		"runs_a_day":   "La planification a atteint son nombre d'exécutions pour une journée.",
		"day_bound":    "La planification a atteint sa limite de dépenses pour une journée.",
		"no_bound":     "Aucune limite de dépenses n'est définie pour l'ensemble des planifications.",
		"no_room":      "Trop d'exécutions planifiées étaient en cours en même temps.",
		"refused":      "Le service qui exécute les agents a refusé le démarrage.",
		"confirm_due":  "Personne n'a confirmé à temps que la planification est encore nécessaire.",
	},
}

// builtinWordsIn are the words of the built-in texts that have them in each language: by mail, then by language.
var builtinWordsIn = map[string]map[string]words{"dagr/run_ended": {}, "dagr/not_started": {}, "dagr/schedule_held": {}}

func init() {
	for lang := range dagrOutcomes {
		builtinWordsIn["dagr/run_ended"][lang] = words{"outcome": dagrOutcomes[lang]}
		builtinWordsIn["dagr/not_started"][lang] = words{"reason": dagrReasons[lang]}
		builtinWordsIn["dagr/schedule_held"][lang] = words{"reason": dagrReasons[lang]}
	}
}

// primary is the language of a tag without its region, in small letters.
func primary(tag string) string {
	lang, _, _ := strings.Cut(strings.ToLower(tag), "-")
	return lang
}

// Builtin is the built-in text of a mail in the language of tag, or else in English.
func Builtin(name, tag string) Text {
	texts := builtins[name].texts
	if t, ok := texts[primary(tag)]; ok {
		return t
	}
	return texts["en"]
}

// builtinSays is the words of a built-in text in the language of tag, or else in English, or those it has in English
// only.
func builtinSays(name, tag string) words {
	in, ok := builtinWordsIn[name]
	if !ok {
		return builtinWords[name]
	}
	if w, ok := in[primary(tag)]; ok {
		return w
	}
	return in["en"]
}
