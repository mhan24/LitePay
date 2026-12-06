import React from "react";
import { Toaster as Sonner } from "sonner";
import { useTheme } from "../../lib/theme";

export function Toaster() {
  const { theme } = useTheme();
  return (
    <Sonner
      theme={theme}
      position="bottom-right"
      richColors
      closeButton
      toastOptions={{
        style: {
          borderRadius: "12px",
          fontFamily: "inherit",
        },
      }}
    />
  );
}
