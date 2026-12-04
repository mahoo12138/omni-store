import { makeStyles, shorthands } from '@fluentui/react-components'
import { media } from '../../styles/media'

export const useStyles = makeStyles({
  toolbar: {
  'display': 'flex',
  'alignItems': 'center',
  'justifyContent': 'space-between',
  'flexWrap': 'wrap',
  ...shorthands.gap('8px'),
  'marginBottom': '16px',
  },
  toolbarGroup: {
  'display': 'flex',
  'alignItems': 'center',
  ...shorthands.gap('8px'),
  'flexWrap': 'wrap',
  },
  searchBox: {
  'position': 'relative',
  'display': 'inline-flex',
  'alignItems': 'center',
  },
  searchIcon: {
  'position': 'absolute',
  'left': '10px',
  'color': 'var(--colorNeutralForeground2)',
  'pointerEvents': 'none',
  'display': 'inline-flex',
  },
  searchInput: {
  'height': '36px',
  'width': '220px',
  ...shorthands.padding('0', '12px', '0', '34px'),
  'fontSize': '14px',
  'fontFamily': 'var(--fontFamilyBase)',
  'color': 'var(--colorNeutralForeground1)',
  'backgroundColor': 'var(--colorNeutralBackground1)',
  ...shorthands.borderWidth('1px'), ...shorthands.borderStyle('solid'), ...shorthands.borderColor('var(--colorNeutralStroke2)'),
  ...shorthands.borderRadius('var(--borderRadiusMedium)'),
  'outline': 'none',
  'transitionProperty': 'border-color', 'transitionDuration': 'var(--durationNormal)', 'transitionTimingFunction': 'var(--curveDecelerateMax)',
  '&::placeholder': {
    'color': 'var(--colorNeutralForeground2)',
  },
  '&:focus': {
    ...shorthands.borderColor('var(--colorBrandBackground)'),
  },
  [media.sm]: {
    'width': '150px',
  },
  },
  tableWrap: {
  'width': '100%',
  'minWidth': '0px',
  'backgroundColor': 'var(--colorNeutralBackground1)',
  ...shorthands.borderWidth('1px'), ...shorthands.borderStyle('solid'), ...shorthands.borderColor('var(--colorNeutralStroke2)'),
  ...shorthands.borderRadius('var(--borderRadiusLarge)'),
  'overflowX': 'auto',
  [media.lg]: {
    'overflowX': 'hidden',
  },
  },
  table: {
  'width': '100%',
  'borderCollapse': 'collapse',
  // Fluent Table 原生模式默认 table-layout:fixed；文件列表需要按内容自适应列宽。
  'tableLayout': 'auto',
  'fontSize': '14px',
  },
  th: {
  'textAlign': 'left',
  'paddingTop': '12px',
  'paddingBottom': '12px',
  'paddingRight': '16px',
  'color': 'var(--colorNeutralForeground2)',
  'fontWeight': 500,
  'fontSize': '13px',
  'borderBottomWidth': '1px', 'borderBottomStyle': 'solid', 'borderBottomColor': 'var(--colorNeutralStroke2)',
  'whiteSpace': 'nowrap',
  [media.lg]: {
    'display': 'flex',
    'alignItems': 'center',
    'height': 'auto',
    'paddingTop': '10px',
    'paddingBottom': '10px',
    'paddingRight': '12px',
  },
  [media.sm]: {
    'paddingTop': '8px',
    'paddingBottom': '8px',
    'paddingRight': '8px',
  },
  },
  thStandalone: {
  'paddingLeft': '16px',
  [media.lg]: {
    'paddingLeft': '12px',
  },
  },
  thSelectable: {
  'paddingLeft': '16px',
  [media.lg]: {
    'paddingLeft': '12px',
  },
  [media.sm]: {
    'paddingLeft': '4px',
  },
  },
  detailHeading: {
  'textAlign': 'left',
  ...shorthands.padding('12px', '16px'),
  'color': 'var(--colorNeutralForeground2)',
  'fontWeight': 500,
  'fontSize': '13px',
  'borderBottomWidth': '1px', 'borderBottomStyle': 'solid', 'borderBottomColor': 'var(--colorNeutralStroke2)',
  'whiteSpace': 'nowrap',
  [media.lg]: {
    'display': 'none',
  },
  },
  selectionTh: {
  ...shorthands.padding('12px', '16px'),
  'color': 'var(--colorNeutralForeground2)',
  'fontWeight': 500,
  'fontSize': '13px',
  'borderBottomWidth': '1px', 'borderBottomStyle': 'solid', 'borderBottomColor': 'var(--colorNeutralStroke2)',
  'whiteSpace': 'nowrap',
  'width': '42px',
  'paddingRight': '0px',
  'textAlign': 'center',
  [media.lg]: {
    'display': 'flex',
    'alignItems': 'center',
    'justifyContent': 'center',
    'width': '44px',
    'height': 'auto',
    ...shorthands.padding('6px', '0px'),
  },
  [media.sm]: {
    ...shorthands.padding('4px', '0px'),
  },
  },
  row: {
  'transitionProperty': 'background-color', 'transitionDuration': 'var(--durationNormal)', 'transitionTimingFunction': 'var(--curveDecelerateMax)',
  '&:hover': {
    'backgroundColor': 'var(--colorNeutralBackground1Hover)',
  },
  },
  mobileRow: {
  [media.lg]: {
    'display': 'grid',
    // 名称 + 操作同处一行；操作不再被挤到第二行（那会溢出到下一行并挡住勾选框）。
    'gridTemplateColumns': 'minmax(0, 1fr) auto',
  },
  },
  selectableRow: {
  [media.lg]: {
    'display': 'grid',
    'gridTemplateColumns': '44px minmax(0, 1fr) auto',
  },
  },
  dropTarget: {
  'backgroundColor': 'var(--colorBrandBackground2)',
  'outline': `2px solid var(--colorBrandBackground)`,
  'outlineOffset': '-2px',
  },
  td: {
  ...shorthands.padding('10px', '16px'),
  'whiteSpace': 'nowrap',
  'color': 'var(--colorNeutralForeground2)',
  },
  detailCell: {
  ...shorthands.padding('10px', '16px'),
  'whiteSpace': 'nowrap',
  'color': 'var(--colorNeutralForeground2)',
  [media.lg]: {
    'display': 'none',
  },
  },
  selectionCell: {
  ...shorthands.padding('10px', '16px'),
  'whiteSpace': 'nowrap',
  'color': 'var(--colorNeutralForeground2)',
  'width': '42px',
  'paddingRight': '0px',
  'textAlign': 'center',
  [media.lg]: {
    'display': 'flex',
    'alignItems': 'center',
    'justifyContent': 'center',
    'width': '44px',
    // Fluent TableCell 的固定高度会打断栅格行的自适应高度，窄屏统一交还给内容。
    'height': 'auto',
    ...shorthands.padding('8px', '0px'),
  },
  },
  checkboxTarget: {
  'display': 'inline-flex',
  'alignItems': 'center',
  'justifyContent': 'center',
  'cursor': 'pointer',
  [media.lg]: {
    'width': '44px',
    'height': '44px',
  },
  },
  nameCell: {
  'paddingTop': '10px',
  'paddingBottom': '10px',
  'paddingRight': '16px',
  'whiteSpace': 'nowrap',
  'color': 'var(--colorNeutralForeground2)',
  [media.lg]: {
    'height': 'auto',
    'minWidth': '0px',
    'paddingTop': '10px',
    'paddingBottom': '10px',
    'paddingRight': '12px',
  },
  [media.sm]: {
    'paddingRight': '8px',
  },
  },
  nameCellStandalone: {
  'paddingLeft': '16px',
  [media.lg]: {
    'paddingLeft': '12px',
  },
  },
  nameCellSelectable: {
  'paddingLeft': '16px',
  [media.lg]: {
    'paddingLeft': '12px',
  },
  [media.sm]: {
    'paddingLeft': '4px',
  },
  },
  mobileMeta: {
  'display': 'none',
  [media.lg]: {
    'display': 'block',
    'minWidth': '0px',
    'maxWidth': '100%',
    ...shorthands.overflow('hidden'),
    'textOverflow': 'ellipsis',
    'whiteSpace': 'nowrap',
    'color': 'var(--colorNeutralForeground3)',
    'fontSize': '12px',
    'lineHeight': '16px',
    'fontVariantNumeric': 'tabular-nums',
  },
  },
  nameWrap: {
  'display': 'flex',
  'alignItems': 'center',
  'minWidth': '0px',
  'columnGap': '12px',
  [media.sm]: {
    'columnGap': '10px',
  },
  },
  nameIcon: {
  'display': 'inline-flex',
  'alignItems': 'center',
  'justifyContent': 'center',
  'flexShrink': 0,
  },
  nameContent: {
  'display': 'flex',
  'flexDirection': 'column',
  'minWidth': '0px',
  'flex': '1 1 0%',
  [media.lg]: {
    'rowGap': '3px',
  },
  },
  nameInner: {
  'display': 'flex',
  'alignItems': 'center',
  'columnGap': '6px',
  'minWidth': '0px',
  'width': '100%',
  },
  nameSuffix: {
  'display': 'inline-flex',
  'alignItems': 'center',
  'flexShrink': 0,
  },
  nameLink: {
  'minWidth': '0px',
  'maxWidth': '100%',
  ...shorthands.overflow('hidden'),
  'textOverflow': 'ellipsis',
  'whiteSpace': 'nowrap',
  'color': 'var(--colorNeutralForeground1)',
  'cursor': 'pointer',
  'background': 'none',
  ...shorthands.borderStyle('none'),
  ...shorthands.padding('0px'),
  'font': 'inherit',
  'textAlign': 'left',
  'transitionProperty': 'color', 'transitionDuration': 'var(--durationNormal)', 'transitionTimingFunction': 'var(--curveDecelerateMax)',
  '&:hover': {
    'color': 'var(--colorBrandBackground)',
  },
  [media.sm]: {
    'fontWeight': 500,
  },
  },
  nameStatic: {
  'minWidth': '0px',
  'maxWidth': '100%',
  ...shorthands.overflow('hidden'),
  'textOverflow': 'ellipsis',
  'whiteSpace': 'nowrap',
  'color': 'var(--colorNeutralForeground1)',
  },
  nameMuted: {
  'minWidth': '0px',
  'maxWidth': '100%',
  ...shorthands.overflow('hidden'),
  'textOverflow': 'ellipsis',
  'whiteSpace': 'nowrap',
  'color': 'var(--colorNeutralForeground2)',
  },
  actionsCell: {
  ...shorthands.padding('10px', '16px'),
  'whiteSpace': 'nowrap',
  'color': 'var(--colorNeutralForeground2)',
  [media.lg]: {
    // 窄屏栅格里 td 是栅格项，改为 flex 让操作图标在行高内垂直居中。
    'display': 'flex',
    'alignItems': 'center',
    'justifyContent': 'flex-end',
    'height': 'auto',
    ...shorthands.padding('10px', '12px', '10px', '0px'),
  },
  [media.sm]: {
    ...shorthands.padding('8px', '4px', '8px', '0px'),
  },
  },
  actions: {
  'display': 'inline-flex',
  'alignItems': 'center',
  ...shorthands.gap('2px'),
  },
  actionBtn: {
  'display': 'inline-flex',
  'alignItems': 'center',
  'justifyContent': 'center',
  'width': '30px',
  'height': '30px',
  'background': 'none',
  ...shorthands.borderStyle('none'),
  ...shorthands.borderRadius('var(--borderRadiusSmall)'),
  'color': 'var(--colorNeutralForeground2)',
  'cursor': 'pointer',
  'transitionProperty': 'background-color, color', 'transitionDuration': 'var(--durationNormal)', 'transitionTimingFunction': 'var(--curveDecelerateMax)',
  '&:hover': {
    'backgroundColor': 'var(--colorBrandBackground2)',
    'color': 'var(--colorBrandBackground)',
  },
  [media.lg]: {
    'width': '44px',
    'height': '44px',
  },
  },
  actionBtnDanger: {
  'display': 'inline-flex',
  'alignItems': 'center',
  'justifyContent': 'center',
  'width': '30px',
  'height': '30px',
  'background': 'none',
  ...shorthands.borderStyle('none'),
  ...shorthands.borderRadius('var(--borderRadiusSmall)'),
  'color': 'var(--colorNeutralForeground2)',
  'cursor': 'pointer',
  'transitionProperty': 'background-color, color', 'transitionDuration': 'var(--durationNormal)', 'transitionTimingFunction': 'var(--curveDecelerateMax)',
  '&:hover': {
    'backgroundColor': 'var(--colorBrandBackground2)',
    'color': 'var(--colorBrandBackground)',
  },
  [media.lg]: {
    'width': '44px',
    'height': '44px',
    ...shorthands.padding('12px', '0px'),
  },
  },
  skeletonRow: {
  'height': '14px',
  ...shorthands.margin('16px', '16px'),
  ...shorthands.borderRadius('var(--borderRadiusSmall)'),
  'background': `linear-gradient(90deg, var(--colorNeutralBackground1Hover) 25%, var(--colorNeutralStroke2) 50%, var(--colorNeutralBackground1Hover) 75%)`,
  'backgroundSize': '200% 100%',
  'animation': `omnistore-shimmer 1.4s linear infinite`,
  },
  pager: {
  'display': 'flex',
  'alignItems': 'center',
  'justifyContent': 'flex-end',
  ...shorthands.gap('8px'),
  'marginTop': '16px',
  'fontSize': '13px',
  'color': 'var(--colorNeutralForeground2)',
  },
})
