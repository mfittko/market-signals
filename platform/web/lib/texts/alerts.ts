import type { Texts } from '../text.ts';

export const alerts = {
  'Notifications': ['Notificaciones', 'Benachrichtigungen', 'Notifications'],
  'Choose channels in Settings.': ['Elige los canales en Ajustes.', 'Wähle die Kanäle in den Einstellungen.', 'Choisissez les canaux dans Paramètres.'],
  'Show fewer': ['Mostrar menos', 'Weniger anzeigen', 'Afficher moins'],
  'Show all {n}': ['Mostrar todos los {n}', 'Alle {n} anzeigen', 'Afficher les {n}'],
  'Signal alerts per instrument': ['Alertas de señales por instrumento', 'Signalalarme pro Instrument', 'Alertes de signaux par instrument'],
  'The watched pairs and their alerts are under {link}.': ['Los pares vigilados y sus alertas están en {link}.', 'Die überwachten Paare und ihre Alarme stehen unter {link}.', 'Les paires surveillées et leurs alertes se trouvent dans {link}.'],
  'Signal values': ['Valores de las señales', 'Signalwerte', 'Valeurs des signaux'],
  'These values apply to all pairs. The paper bots use them too. Alert rules and the checks of agent positions use the impulse values.': [
    'Estos valores se aplican a todos los pares. Los bots de simulación, que no mueven dinero real, también los usan. Las reglas de alerta y las comprobaciones de las posiciones de los agentes usan los valores de los impulsos.',
    'Diese Werte gelten für alle Paare. Auch die Paper-Bots, die kein echtes Geld bewegen, verwenden sie. Alarmregeln und die Prüfungen der Agentenpositionen verwenden die Impulswerte.',
    'Ces valeurs s’appliquent à toutes les paires. Les bots de simulation, qui n’engagent pas d’argent réel, les utilisent aussi. Les règles d’alerte et les contrôles des positions des agents utilisent les valeurs des impulsions.'],
  'Saved. The next check uses these values.': ['Guardado. La próxima comprobación usará estos valores.', 'Gespeichert. Die nächste Prüfung verwendet diese Werte.', 'Enregistré. Le prochain contrôle utilisera ces valeurs.'],
} satisfies Texts;
