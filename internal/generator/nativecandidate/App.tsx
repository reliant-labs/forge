import React from "react";
import { View } from "react-native";
import "./styles/global.css";
import Button from "./src/components/button";
import Input from "./src/components/input";
import { showConfirmationDialog } from "./src/components/confirmation-dialog";

export default function App() {
  return <View><Input label="Name" placeholder="Enter name" /><Button onPress={() => showConfirmationDialog({ title: "Confirm?", confirmLabel: "Confirm", cancelLabel: "Cancel", onConfirm: () => {} })}>Continue</Button></View>;
}
