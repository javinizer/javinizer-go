import type { Actress } from '$lib/api/types';

export interface ActressViewProps {
	actresses: Actress[];
	itemDelay: (index: number) => number;
	getDisplayName: (actress: Actress) => string;
	isSelected: (actress: Actress) => boolean;
	onToggleSelection: (actress: Actress) => void;
	onStartEdit: (actress: Actress) => void;
	onRemoveActress: (actress: Actress) => void;
	deletePending: boolean;
}
