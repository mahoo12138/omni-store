import { makeStyles, shorthands, tokens } from '@fluentui/react-components'
import { media } from '../../styles/media'

export const useStyles = makeStyles({
  trigger: {
    'display': 'inline-flex',
    'alignItems': 'center',
    'justifyContent': 'center',
    'width': '28px',
    'height': '28px',
    'background': 'none',
    ...shorthands.borderStyle('none'),
    ...shorthands.borderRadius(tokens.borderRadiusSmall),
    'color': tokens.colorNeutralForeground2,
    'cursor': 'pointer',
    'transitionProperty': 'background-color, color',
    'transitionDuration': tokens.durationNormal,
    'transitionTimingFunction': tokens.curveDecelerateMax,
    '&:hover': {
      'backgroundColor': tokens.colorBrandBackground2,
      'color': tokens.colorBrandForeground1,
    },
    '&:active': {
      'backgroundColor': tokens.colorNeutralBackground1Pressed,
      'color': tokens.colorNeutralForeground1,
    },
    [media.sm]: {
      'width': '44px',
      'height': '44px',
      ...shorthands.borderRadius(tokens.borderRadiusMedium),
    },
    'flexShrink': 0,
  },
})
