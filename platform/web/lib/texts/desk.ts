import type { Texts } from '../text.ts';

export const desk = {
  'Price data is back': ['Vuelve a haber precios', 'Die Kurse sind wieder da', 'Les prix sont de retour'],
  'Signals and closed trades are from {time}.': [
    'Última lectura de las señales y las operaciones cerradas: {time}.',
    'Stand der Signale und der geschlossenen Trades: {time}.',
    'Dernière lecture des signaux et des transactions fermées : {time}.'],
  'Update the order': ['Actualizar el orden', 'Reihenfolge erneuern', 'Actualiser l’ordre'],
} satisfies Texts;
