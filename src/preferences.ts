import { create } from "zustand";
import { persist } from "zustand/middleware";

export const activityColumns = {
  key: "API key",
  speed: "Speed",
  transport: "Transport",
} as const;
export type ActivityColumn = keyof typeof activityColumns;

export const usePreferences = create<{
  hour12: boolean;
  setHour12: (hour12: boolean) => void;
  estimates: boolean;
  setEstimates: (estimates: boolean) => void;
  columns: ActivityColumn[];
  setColumns: (columns: ActivityColumn[]) => void;
}>()(
  persist(
    (set) => ({
      hour12: true,
      setHour12: (hour12) => set({ hour12 }),
      estimates: false,
      setEstimates: (estimates) => set({ estimates }),
      columns: ["key", "speed"],
      setColumns: (columns) => set({ columns }),
    }),
    {
      name: "ai-funnel-preferences",
      partialize: (state) => ({
        hour12: state.hour12,
        estimates: state.estimates,
        columns: state.columns,
      }),
    },
  ),
);

// Whether requests that reported no usage count at their estimate.
export const useEstimates = () => usePreferences((state) => state.estimates);
export const useHourCycle = () =>
  usePreferences((state) => (state.hour12 ? "h12" : "h23"));
