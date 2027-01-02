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
  'Largest trade now: {size}': ['Operación máxima ahora: {size}', 'Größter Trade jetzt: {size}', 'Transaction maximale actuelle : {size}'],
  'It locks {locked}, {pct}% of the account.': ['Bloquea {locked}, el {pct}% de la cuenta.', 'Er bindet {locked}, {pct}% des Kontos.', 'Elle bloque {locked}, soit {pct}% du compte.'],
  'It locks {locked}. This instrument may lock {pct}% of the account, and {already} is locked already.': [
    'Bloquea {locked}. Este instrumento puede bloquear el {pct}% de la cuenta, y {already} ya están bloqueados.',
    'Er bindet {locked}. Dieses Instrument darf {pct}% des Kontos binden, und {already} sind schon gebunden.',
    'Elle bloque {locked}. Cet instrument peut bloquer {pct}% du compte, et {already} sont déjà bloqués.'],
  'Each 1% against it loses {loss}.': ['Cada 1% en contra pierde {loss}.', 'Je 1% Gegenbewegung gehen {loss} verloren.', 'Chaque 1% contre elle perd {loss}.'],
  'No trade is possible now. The paper account is halted.': ['Ahora no es posible operar. La cuenta de simulación está detenida.', 'Jetzt ist kein Trade möglich. Das Paper-Konto ist angehalten.', 'Aucune transaction n’est possible maintenant. Le compte de simulation est arrêté.'],
  'No trade is possible now. {open} of {max} positions are open.': ['Ahora no es posible operar. Hay {open} de {max} posiciones abiertas.', 'Jetzt ist kein Trade möglich. {open} von {max} Positionen sind offen.', 'Aucune transaction n’est possible maintenant. {open} positions sur {max} sont ouvertes.'],
  'No trade is possible now. This instrument has used its share of the account.': ['Ahora no es posible operar. Este instrumento ha agotado su parte de la cuenta.', 'Jetzt ist kein Trade möglich. Dieses Instrument hat seinen Anteil am Konto aufgebraucht.', 'Aucune transaction n’est possible maintenant. Cet instrument a utilisé sa part du compte.'],
  'No trade is possible now. The account has no money left for a trade.': ['Ahora no es posible operar. A la cuenta no le queda dinero para una operación.', 'Jetzt ist kein Trade möglich. Das Konto hat kein Geld mehr für einen Trade.', 'Aucune transaction n’est possible maintenant. Le compte n’a plus d’argent pour une transaction.'],
  'The largest trade needs {locked}, and only {free} is free. The bot can still open a smaller one.': [
    'La operación máxima necesita {locked}, y solo {free} están libres. El bot aún puede abrir una más pequeña.',
    'Der größte Trade braucht {locked}, und nur {free} sind frei. Der Bot kann trotzdem einen kleineren öffnen.',
    'La transaction maximale nécessite {locked}, et seuls {free} sont libres. Le bot peut encore en ouvrir une plus petite.'],
  'The largest trade could not be read. Reload the page to try again.': ['No se pudo leer la operación máxima. Recarga la página para intentarlo de nuevo.', 'Der größte Trade konnte nicht gelesen werden. Lade die Seite neu, um es noch einmal zu versuchen.', 'La transaction maximale n’a pas pu être lue. Rechargez la page pour réessayer.'],
} satisfies Texts;
