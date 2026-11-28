import type { OnboardingStatus } from '@/domain';
import type { OnboardingStep } from '@/logic/onboarding';

export interface StepProps {
  status: OnboardingStatus;
  step: OnboardingStep;
  index: number;
  refresh: () => void;
  refreshing: boolean;
}
