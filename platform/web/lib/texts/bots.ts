import type { Texts } from '../text.ts';

export const bots = {
  'Last skipped bar: {time}. {reason}': ['Última vela omitida: {time}. {reason}', 'Zuletzt ausgelassene Kerze: {time}. {reason}', 'Dernière bougie ignorée : {time}. {reason}'],
  'Paid decisions were off.': ['Las decisiones de pago estaban desactivadas.', 'Bezahlte Entscheidungen waren ausgeschaltet.', 'Les décisions payantes étaient désactivées.'],
  'The bot was paused after its loss limit.': ['El bot estaba en pausa tras alcanzar su límite de pérdidas.', 'Der Bot war nach seinem Verlustlimit pausiert.', 'Le bot était en pause après sa limite de pertes.'],
  'The paper account was halted.': ['La cuenta de simulación, sin dinero real, estaba detenida.', 'Das Paper-Konto ohne echtes Geld war angehalten.', 'Le compte de simulation, sans argent réel, était arrêté.'],
  'The bot had no strategy with an active version.': ['El bot no tenía ninguna estrategia con una versión activa.', 'Der Bot hatte keine Strategie mit einer aktiven Version.', 'Le bot n’avait aucune stratégie avec une version active.'],
  'Its strategy did not cover this pair.': ['Su estrategia no incluía este par.', 'Seine Strategie galt nicht für dieses Paar.', 'Sa stratégie ne couvrait pas cette paire.'],
  'The pair was not watched.': ['El par no estaba vigilado.', 'Das Paar wurde nicht überwacht.', 'La paire n’était pas surveillée.'],
  'The daily budget for Alpaca instruments was used up.': ['El presupuesto diario para los instrumentos de Alpaca estaba agotado.', 'Das Tagesbudget für Instrumente von Alpaca war aufgebraucht.', 'Le budget quotidien pour les instruments d’Alpaca était épuisé.'],
  'No time was left for the model call.': ['No quedaba tiempo para la llamada al modelo.', 'Für den Aufruf des Modells blieb keine Zeit.', 'Il ne restait plus de temps pour l’appel au modèle.'],
  'The last skipped bar shows until the api starts again. A bar without a signal is not shown.': [
    'La última vela omitida se muestra hasta que la api se reinicia. Una vela sin señal no se muestra.',
    'Die zuletzt ausgelassene Kerze steht hier, bis die api neu startet. Eine Kerze ohne Signal wird nicht angezeigt.',
    'La dernière bougie ignorée s’affiche jusqu’au redémarrage de l’api. Une bougie sans signal n’est pas affichée.'],
} satisfies Texts;
