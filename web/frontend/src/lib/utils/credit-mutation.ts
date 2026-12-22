export interface CreditMutation {
	isCurrent: () => boolean;
	finish: (error?: unknown) => Promise<void>;
}

export type BeginCreditMutation = (key: string, movieContentId: string) => CreditMutation | null;
