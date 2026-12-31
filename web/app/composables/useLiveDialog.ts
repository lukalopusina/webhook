import type { SampleTab } from '~/utils/samples'

/** The large window that is open above the diagram; at most one. */
export type LiveDialogState =
  | { kind: 'table'; title: string; tabs: SampleTab[]; start?: number }
  | { kind: 'merchants'; merchant?: string }
  | { kind: 'order'; merchant?: string; order?: string }
  | { kind: 'responses' }

const dialog = shallowRef<LiveDialogState | null>(null)
export const useLiveDialog = () => dialog
